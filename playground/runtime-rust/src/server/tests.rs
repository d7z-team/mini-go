use crate::{DebugSession, transport};
use serde_json::json;
use std::time::Duration;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

#[tokio::test]
async fn launch_precompiled_image_and_stop_at_mapped_source_line() {
    let root = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../testdata/debug");
    let breakpoint: serde_json::Value =
        serde_json::from_slice(&std::fs::read(root.join("breakpoint.json")).unwrap()).unwrap();
    let sources: serde_json::Value =
        serde_json::from_slice(&std::fs::read(root.join("sources.json")).unwrap()).unwrap();
    let path = breakpoint["Source"].as_str().unwrap();
    let expected_source = sources[path]["text"].as_str().unwrap().to_owned();
    let mut debug = DebugSession::default();
    debug.launch_image(&json!({
        "image": root.join("image.json"), "symbols": root.join("symbols.json"), "sources": sources
    })).await.unwrap();
    let bound = debug
        .request(
            "setBreakpoints",
            &json!({
                "source":{"path":breakpoint["Source"]}, "breakpoints":[{"line":breakpoint["Line"]}]
            }),
        )
        .unwrap();
    assert_eq!(bound["breakpoints"][0]["verified"], true);
    debug.request("configurationDone", &json!({})).unwrap();
    let mut stopped = false;
    let mut terminated = false;
    for _ in 0..100 {
        debug.poll().unwrap();
        for event in debug.events().unwrap() {
            if event["event"] == "stopped" {
                assert!(!stopped, "repeated stop in the same inline expression");
                assert_eq!(event["body"]["reason"], breakpoint["StopReason"]);
                let thread = json!({"threadId": event["body"]["threadId"]});
                let stack = debug.request("stackTrace", &thread).unwrap();
                assert_eq!(stack["stackFrames"].as_array().unwrap().len(), 3);
                let top = &stack["stackFrames"][0];
                assert_eq!(top["source"]["path"], path);
                assert_eq!(top["line"], breakpoint["Line"]);
                let source = debug
                    .request("source", &json!({"source":{"path":path}}))
                    .unwrap();
                assert_eq!(source["content"], expected_source);
                debug.request("continue", &thread).unwrap();
                stopped = true;
            }
            terminated |= event["event"] == "terminated";
        }
        if terminated {
            break;
        }
    }
    debug.close();
    assert!(stopped && terminated);
}

#[tokio::test]
async fn dap_connection_preserves_response_event_order_and_closes_on_eof() {
    let (client, stream) = tokio::io::duplex(8192);
    let (input, output) = tokio::io::split(stream);
    let server = tokio::spawn(DebugSession::default().serve(input, output));
    let (mut reader, mut writer) = tokio::io::split(client);
    let mut pipeline = Vec::new();
    transport::write(&mut pipeline, &json!({"seq": 1, "command": "initialize"}))
        .await
        .unwrap();
    transport::write(&mut pipeline, &json!({"seq": 2, "command": "unknown"}))
        .await
        .unwrap();
    writer.write_all(&pipeline).await.unwrap();
    let response = transport::read(&mut reader).await.unwrap().unwrap();
    assert_eq!(response["request_seq"], 1);
    assert_eq!(response["success"], true);
    let initialized = transport::read(&mut reader).await.unwrap().unwrap();
    assert_eq!(initialized["event"], "initialized");
    assert!(initialized["seq"].as_u64() > response["seq"].as_u64());
    let response = transport::read(&mut reader).await.unwrap().unwrap();
    assert_eq!(response["request_seq"], 2);
    assert_eq!(response["success"], false);
    writer.shutdown().await.unwrap();
    tokio::time::timeout(Duration::from_secs(2), server)
        .await
        .unwrap()
        .unwrap()
        .unwrap();
    assert!(transport::read(&mut reader).await.unwrap().is_none());
}

#[tokio::test]
async fn failed_output_releases_the_connection_reader() {
    let (mut client, input) = tokio::io::duplex(8192);
    let (output, receiver) = tokio::io::duplex(8192);
    drop(receiver);
    let server = tokio::spawn(DebugSession::default().serve(input, output));
    transport::write(&mut client, &json!({"seq": 1, "command": "initialize"}))
        .await
        .unwrap();
    assert!(
        tokio::time::timeout(Duration::from_secs(2), server)
            .await
            .unwrap()
            .unwrap()
            .is_err()
    );
    assert_eq!(client.read(&mut [0]).await.unwrap(), 0);
}

#[tokio::test]
async fn malformed_input_cancels_a_backpressured_writer() {
    let (mut client, input) = tokio::io::duplex(8192);
    let (output, _unread) = tokio::io::duplex(1);
    let server = tokio::spawn(DebugSession::default().serve(input, output));
    for sequence in 1..=40 {
        transport::write(
            &mut client,
            &json!({"seq": sequence, "command": "initialize"}),
        )
        .await
        .unwrap();
        tokio::task::yield_now().await;
    }
    client.write_all(b"invalid header\r\n\r\n").await.unwrap();
    assert!(
        tokio::time::timeout(Duration::from_secs(2), server)
            .await
            .unwrap()
            .unwrap()
            .is_err()
    );
    assert_eq!(client.read(&mut [0]).await.unwrap(), 0);
}
