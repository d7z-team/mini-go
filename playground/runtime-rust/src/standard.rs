use crate::{InstructionBinding, OpFrame, standard_generated::*};

pub(crate) const BINDINGS: [InstructionBinding; 2] = [
    InstructionBinding {
        spec: FIND_BYTE_SPEC,
        execute: find_byte,
    },
    InstructionBinding {
        spec: SHA256_COMPRESS_SPEC,
        execute: sha256_compress,
    },
];

fn find_byte(frame: &mut OpFrame<'_>) {
    let key = frame.bits(FIND_BYTE_INPUT_KEY) as u8;
    let offset = frame.data(FIND_BYTE_INPUT_S).iter().position(|&b| b == key);
    frame.set_bits(FIND_BYTE_RESULT_0, offset.map_or(u64::MAX, |i| i as u64));
}

fn sha256_compress(frame: &mut OpFrame<'_>) {
    let stride = frame.input(SHA256_COMPRESS_INPUT_STATE).stride;
    let state = frame.data(SHA256_COMPRESS_INPUT_STATE);
    let mut words = [0u32; 8];
    for (i, word) in words.iter_mut().enumerate() {
        let start = i * stride;
        *word = u32::from_le_bytes(state[start..start + 4].try_into().unwrap());
    }
    // A byte slice can refer to compact bytes or full-width array elements.
    let input = frame.input(SHA256_COMPRESS_INPUT_DATA);
    assert_eq!(input.len, 64, "expected one SHA256 block");
    let bytes = frame.data(SHA256_COMPRESS_INPUT_DATA);
    let block: [u8; 64] = std::array::from_fn(|i| bytes[i * input.stride]);
    sha2::compress256(&mut words, &[block.into()]);
    let result = frame.result(SHA256_COMPRESS_RESULT_0);
    for (i, word) in words.iter().enumerate() {
        let start = i * stride;
        result[start..start + 4].copy_from_slice(&word.to_le_bytes());
    }
}
