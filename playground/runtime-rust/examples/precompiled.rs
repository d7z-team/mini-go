//! Run an integer entry repeatedly on a single instance.
use mini_go::{HostValue, InstanceOptions, LoadOptions, Program, ffi::Cancellation};
use std::sync::Arc;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mut arguments = std::env::args().skip(1);
    let path = arguments
        .next()
        .ok_or("expected image path followed by integers")?;
    if arguments.len() == 0 {
        return Err("expected at least one integer".into());
    }
    let program = Arc::new(Program::load(
        &std::fs::read(path)?,
        LoadOptions::default(),
    )?);
    let instance = program.instantiate(InstanceOptions::default())?;
    let cancellation = Cancellation::default();
    let outcome = (|| -> Result<(), Box<dyn std::error::Error>> {
        for input in arguments {
            let execution = instance.start("default", &[HostValue::int(input.parse()?)])?;
            let result = execution.wait(&cancellation)?;
            execution.wait_scope(&cancellation)?;
            let [answer] = result.roots.as_slice() else {
                return Err("expected one result".into());
            };
            println!("{}", answer.integer()?);
        }
        Ok(())
    })();
    let closed = instance.shutdown(&cancellation);
    outcome?;
    closed?;
    Ok(())
}
