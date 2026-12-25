//! Mini-Go runtime contracts and execution primitives.
#![forbid(unsafe_code)]

#[cfg(feature = "dap")]
pub mod dap;
#[cfg(feature = "dap-stdio")]
mod server;
#[cfg(feature = "dap-stdio")]
mod transport;
#[cfg(feature = "dap")]
pub use dap::DebugSession;

mod instructions;
mod standard;
#[rustfmt::skip]
mod standard_generated;
pub use instance::instructions::{OpFrame, Operand};
pub use instructions::{InstructionBinding, InstructionSet, InstructionSpec};
pub use managed_storage::StorageRef;
pub use value::{Data as OperandData, Value as OperandValue};
pub mod contract;
#[rustfmt::skip]
pub mod contract_generated;
pub mod environment;
pub mod error;
pub mod execution;
mod executor_pool;
pub mod ffi;
mod heap;
pub mod instance;
pub mod loader;
pub(crate) mod managed_channel;
pub(crate) mod managed_map;
pub(crate) mod managed_storage;
mod operators;
pub mod program;
#[cfg(feature = "rpc")]
pub mod rpc;
pub mod snapshot;
#[cfg(feature = "stdlib-host")]
pub mod stdlib_host;
pub mod symbols;
pub mod types;
mod value;

pub use error::RuntimeError;
pub use execution::Executor;
pub use execution::{
    Debugger, Execution, ExecutionState, InstanceOptions, ScopeStats, SharedInstance as Instance,
};
pub use heap::HeapStats;
pub use instance::patch::{PatchPlan, PatchResult, RevisionInfo};
pub use instance::stats::{InstanceState, Stats};
pub use instance::{ExecutionLimits as Limits, UNLIMITED_STEPS};
pub use loader::LoadLimits as LoadOptions;
pub use program::Program;
pub use snapshot::{HostSnapshot, HostValue, SnapshotLimits};
