use mini_go::DebugSession;

#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    if !std::env::args().skip(1).eq(["dap"]) {
        return Err("usage: mini-go-tools dap".into());
    }
    DebugSession::default()
        .serve(tokio::io::stdin(), tokio::io::stdout())
        .await?;
    Ok(())
}
