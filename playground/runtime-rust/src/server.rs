//! Native DAP connection ownership and request scheduling.
use crate::ffi::Cancellation;
use crate::{dap::DebugSession, transport};
use serde_json::{Value, json};
use std::{
    collections::BTreeMap,
    io,
    sync::{Arc, Mutex},
    time::Duration,
};
use tokio::{
    io::{AsyncRead, AsyncWrite},
    sync::mpsc,
    task::JoinSet,
};

impl DebugSession {
    /// Serve framed messages on caller-supplied streams. Cancellation stays on
    /// the reader task while the owner serially executes protocol requests.
    pub async fn serve<R, W>(mut self, input: R, mut output: W) -> io::Result<()>
    where
        R: AsyncRead + Unpin + Send + 'static,
        W: AsyncWrite + Unpin + Send + 'static,
    {
        let cancellations = Arc::new(Mutex::new(BTreeMap::<String, Cancellation>::new()));
        let (requests, mut incoming) = mpsc::channel(128);
        let mut tasks = JoinSet::new();
        let active = cancellations.clone();
        let reader = tasks.spawn(async move {
            let mut input = tokio::io::BufReader::new(input);
            let result = async {
                while let Some(message) = transport::read(&mut input).await? {
                    if message["command"] == "cancel"
                        && let Some(id) = message["arguments"].get("requestId")
                        && let Some(cancel) = active.lock().unwrap().get(&id.to_string())
                    {
                        cancel.cancel();
                    }
                    let id = message.get("seq").map(Value::to_string);
                    let cancel = Cancellation::default();
                    if let Some(id) = &id {
                        use std::collections::btree_map::Entry;
                        match active.lock().unwrap().entry(id.clone()) {
                            Entry::Vacant(entry) => {
                                entry.insert(cancel.clone());
                            }
                            Entry::Occupied(_) => {
                                return Err(io::Error::other("duplicate active request ID"));
                            }
                        }
                    }
                    // The control reader must remain available under backpressure.
                    requests
                        .try_send((message, id, cancel))
                        .map_err(|_| io::Error::other("protocol request queue exhausted"))?;
                }
                Ok(())
            }
            .await;
            for cancel in active.lock().unwrap().values() {
                cancel.cancel();
            }
            result
        });
        let (outgoing, mut replies) = mpsc::channel(32);
        let active = cancellations.clone();
        tasks.spawn(async move {
            while let Some(message) = replies.recv().await {
                if let Err(error) = transport::write(&mut output, &message).await {
                    for cancel in active.lock().unwrap().values() {
                        cancel.cancel();
                    }
                    return Err(error);
                }
            }
            Ok(())
        });

        let mut sequence = 0_u64;
        let mut tick = tokio::time::interval(Duration::from_millis(5));
        let mut result = {
            let processing = async {
                loop {
                    tokio::select! {
                        request = incoming.recv() => {
                            let Some((message, id, cancel)) = request else { break };
                            let command = message["command"].as_str().unwrap_or("");
                            let result = match command {
                                "launch" => tokio::select! {
                                    biased;
                                    _ = cancel.cancelled() => Err("launch canceled".into()),
                                    result = self.launch_image(&message["arguments"]) => result,
                                },
                                "cancel" => Ok(json!({})),
                                _ => self.request(command, &message["arguments"]).map_err(|e| e.to_string()),
                            };
                            sequence += 1;
                            let mut reply = json!({
                                "seq": sequence, "type": "response", "request_seq": message["seq"],
                                "command": command, "success": result.is_ok(),
                            });
                            match result {
                                Ok(body) => reply["body"] = body,
                                Err(error) => reply["message"] = error.into(),
                            }
                            outgoing.send(reply).await.map_err(io::Error::other)?;
                            if command == "initialize" {
                                sequence += 1;
                                outgoing.send(json!({"seq": sequence, "type": "event", "event": "initialized"}))
                                    .await.map_err(io::Error::other)?;
                            }
                            if let Some(id) = id {
                                cancellations.lock().unwrap().remove(&id);
                            }
                        }
                        _ = tick.tick() => {
                            self.poll().map_err(io::Error::other)?;
                            for mut event in self.events().map_err(io::Error::other)? {
                                sequence += 1;
                                event["seq"] = sequence.into();
                                event["type"] = "event".into();
                                outgoing.send(event).await.map_err(io::Error::other)?;
                            }
                        }
                    }
                }
                Ok(())
            };
            tokio::pin!(processing);
            // Monitor IO failures outside dispatch: a full response queue must
            // not prevent a reader failure from releasing this connection.
            loop {
                tokio::select! {
                    result = &mut processing => break result,
                    Some(completed) = tasks.join_next(), if !tasks.is_empty() => {
                        match completed {
                            Ok(Ok(())) => {}
                            Ok(Err(error)) => break Err(error),
                            Err(error) => break Err(io::Error::other(error)),
                        }
                    }
                }
            }
        };

        reader.abort();
        for cancel in cancellations.lock().unwrap().values() {
            cancel.cancel();
        }
        self.close();
        drop(outgoing);
        if result.is_err() {
            tasks.abort_all();
        }
        while let Some(completed) = tasks.join_next().await {
            match completed {
                Ok(task_result) => result = result.and(task_result),
                Err(error) if error.is_cancelled() => {}
                Err(error) => result = result.and(Err(io::Error::other(error))),
            }
        }
        result
    }

    async fn launch_image(&mut self, args: &Value) -> Result<Value, String> {
        let entry = args["entry"].as_str().unwrap_or("default");
        let path = args["image"]
            .as_str()
            .filter(|path| !path.is_empty())
            .ok_or(
                "launch requires an image path; generate the image with mini-go build -o IMAGE",
            )?;
        let image = tokio::fs::read(path)
            .await
            .map_err(|error| error.to_string())?;
        let symbols = match args["symbols"].as_str() {
            Some(path) => Some(
                tokio::fs::read_to_string(path)
                    .await
                    .map_err(|error| error.to_string())?,
            ),
            None => None,
        };
        let sources = serde_json::from_value(args.get("sources").cloned().unwrap_or(json!({})))
            .map_err(|error| error.to_string())?;
        self.launch(&image, symbols.as_deref(), sources, entry)
            .map_err(|error| error.to_string())?;
        Ok(json!({}))
    }
}

#[cfg(test)]
mod tests;
