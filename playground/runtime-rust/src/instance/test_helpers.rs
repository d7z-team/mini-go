use super::*;
use crate::contract::{self, canonical_json};
use sha2::{Digest, Sha256};

#[path = "../../tests/support/microcode.rs"]
mod microcode;
pub(crate) use microcode::{micro_code, prepare_code};

/// Rebuild a real, validated execution image after changing its single artifact.
pub(super) fn program_with_artifact(update: impl FnOnce(&mut serde_json::Value)) -> Arc<Program> {
    let mut image: wire::ExecutionImage =
        serde_json::from_slice(include_bytes!("../../examples/blocks/arithmetic.json")).unwrap();
    let package = image
        .packages
        .as_mut()
        .unwrap()
        .values_mut()
        .next()
        .unwrap();
    let text: String = serde_json::from_str(package.artifact.as_ref().unwrap().get()).unwrap();
    let mut artifact =
        serde_json::to_value(contract::binary::decode_package(&text).unwrap()).unwrap();
    update(&mut artifact);
    let contract: serde_json::Value = serde_json::from_str(wire::CONTRACT_JSON).unwrap();
    microcode::prepare_code(&mut artifact, &contract);
    let artifact: wire::Artifact = serde_json::from_value(artifact).unwrap();
    let payload = contract::binary::encode_package(&artifact).unwrap();
    package.artifact_hash = format!("{:x}", Sha256::digest(&payload));
    package.artifact = Some(
        serde_json::value::RawValue::from_string(String::from_utf8(payload).unwrap()).unwrap(),
    );
    image.hash.clear();
    image.hash = crate::contract::execution_image_hash(&image);
    Arc::new(Program::load(&canonical_json(&image).unwrap(), Default::default()).unwrap())
}
