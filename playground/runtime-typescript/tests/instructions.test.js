import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "vitest";
import { mutableImage, sealImage } from "./support/runtime-vectors.js";
import * as ops from "../../../testdata/asm/generated/ops";
import { InstructionSet } from "../src/vm/instructions";
import { standardInstructions } from "../src/vm/standard";
import { VirtualMachine } from "../src/vm/vm";
import { executeVM, initializeVM } from "./support/vm.js";

const view = ({ data }) => new DataView(data.buffer, data.byteOffset, data.byteLength);

const instructions = new InstructionSet([
  {
    spec: ops.IncrementSpec,
    execute(f) {
      f.input(0).data[1]++;
      f.setBits(0, BigInt(f.input(1).data[0]));
    },
  },
  {
    spec: ops.RelaySpec,
    execute(f) {
      const src = f.input(1);
      f.input(0).data.set(src.data);
      for (const [i, field] of src.elem.fields.entries())
        f.result(i).set(src.data.subarray(field.offset, field.offset + field.layout.size));
    },
  },
  {
    spec: ops.InspectSpec,
    execute(f) {
      const target = view(f.input(1));
      target.setBigUint64(
        0,
        target.getBigUint64(0, true) +
          BigInt(f.input(0).data[0]) +
          BigInt(view(f.input(2)).getUint16(0, true)) * f.bits(3),
        true,
      );
      const { real, imag } = f.input(5).raw.value;
      f.setComplex(0, real + f.input(4).raw.value, imag);
      f.setValue(1, f.input(2).raw);
    },
  },
  {
    spec: ops.SumU32Spec,
    execute(f) {
      const input = f.input(0),
        v = view(input);
      let total = 0n;
      for (let i = 0; i < input.len; i++) total += BigInt(v.getUint32(i * input.stride, true));
      f.setBits(0, total);
    },
  },
  {
    spec: ops.MoveU32Spec,
    execute(f) {
      const src = f.input(1);
      assert.equal(f.input(0).stride, 4);
      assert.equal(src.stride, 4);
      f.input(0).data.set(src.data);
      f.setBits(0, BigInt(src.len));
    },
  },
  {
    spec: ops.BumpNSpec,
    execute(f) {
      const rows = f.input(0),
        v = view(rows);
      const { offset } = rows.elem.fields.find((field) => field.name === "N");
      for (let i = 0; i < rows.len; i++) {
        const at = i * rows.stride + offset;
        v.setUint32(at, v.getUint32(at, true) + Number(f.bits(1)), true);
      }
    },
  },
  {
    spec: ops.ReplaceByteSpec,
    execute(f) {
      let count = 0n;
      const buf = f.input(0).data;
      for (let i = 0; i < buf.length; i++)
        if (buf[i] === Number(f.bits(1))) {
          buf[i] = Number(f.bits(2));
          count++;
        }
      f.setBits(0, count);
    },
  },
  {
    spec: ops.MulWideSpec,
    execute(f) {
      const v = f.bits(0) * f.bits(1);
      // Exercise raw and typed writes in both orders.
      f.result(0)[0] = 1;
      f.setBits(0, v >> 64n);
      f.setBits(1, 0n);
      view({ data: f.result(1) }).setBigUint64(0, v, true);
    },
  },
  {
    spec: ops.RotateLeftSpec,
    execute(f) {
      const n = f.bits(1) % 64n;
      f.setBits(0, (f.bits(0) << n) | (f.bits(0) >> (64n - n)));
    },
  },
  {
    spec: ops.PeekSpec,
    execute(f) {
      f.setBits(0, 4n);
    },
  },
  {
    spec: ops.OffsetSpec,
    execute(f) {
      f.setBits(0, f.bits(0));
    },
  },
  {
    spec: ops.TransferSpec,
    execute(f) {
      const src = f.input(1);
      for (const { name, offset, layout } of src.elem.fields) {
        if (name === "V" || name === "P")
          f.input(0).data.set(src.data.subarray(offset, offset + layout.size), offset);
      }
    },
  },
]);

test("the loader rejects rehashed changes to declarations, descriptors and queries", async () => {
  const bytes = await readFile(new URL("../../../testdata/asm/o2.json", import.meta.url));
  for (const change of [
    (pkg) => (pkg.instructions[0].fingerprint = ""),
    (pkg, code) => (code.descriptors.extension[0].index = pkg.instructions.length),
    (pkg, code) => (code.descriptors.opset[0].ops = ["missing#op@1"]),
  ]) {
    const image = mutableImage(bytes);
    const pkg = image.packages[image.root].artifact;
    change(pkg, pkg.functions.find((fn) => fn.id === "fn.Mixed").code);
    await assert.rejects(
      VirtualMachine.create(sealImage(image), {}),
      /instruction|contract|operation/i,
    );
  }
});

test("standard and user bindings have unique keys", () => {
  const extra = new InstructionSet([standardInstructions[0]]);
  assert.throws(() => InstructionSet.withStandard(extra), /duplicate instruction binding/);
});

test("scalar access to a slice faults the handler and releases its borrow", async () => {
  const image = await readFile(new URL("../../../testdata/asm/o2.json", import.meta.url));
  const bindings = new InstructionSet([
    {
      spec: ops.SumU32Spec,
      execute(f) {
        try {
          f.setBits(0, f.bits(0));
        } catch (error) {
          throw {
            toString() {
              assert.throws(() => f.input(0), /invalid instruction borrow/);
              return String(error);
            },
          };
        }
      },
    },
  ]);
  const vm = await VirtualMachine.create(image, {}, undefined, bindings);
  try {
    initializeVM(vm);
    assert.throws(() => executeVM(vm, vm.start("main", [])), /expected scalar/);
    assert.throws(() => vm.start("main", []), /instance faulted/);
  } finally {
    vm.close();
    vm.pump(1);
    assert.equal(vm.stats().occupiedBytes, 0n);
  }
});

test("library instructions use the checked contract and revision-local policy", async () => {
  for (const level of [0, 1, 2]) {
    const image = await readFile(new URL(`../../../testdata/asm/o${level}.json`, import.meta.url));
    for (const { options, bindings, hasSum, hasFind } of [
      { options: {}, bindings: instructions, hasSum: true, hasFind: true },
      { options: {}, bindings: undefined, hasSum: false, hasFind: true },
      {
        options: { load: { supportedExtensions: [] } },
        bindings: instructions,
        hasSum: false,
        hasFind: false,
      },
      {
        options: { supportedExtensions: [] },
        bindings: instructions,
        hasSum: false,
        hasFind: false,
      },
      {
        options: { supportedExtensions: [ops.SumU32Spec.key] },
        bindings: instructions,
        hasSum: true,
        hasFind: false,
      },
    ]) {
      const vm = await VirtualMachine.create(image, options, undefined, bindings);
      try {
        initializeVM(vm);
        const run = (entry) => executeVM(vm, vm.start(entry, [])).roots[0].data;
        const both = hasSum && hasFind;
        assert.equal(run("available").Bool, both);
        assert.equal(run("main").Integer, hasSum ? 106n : 6n);
        for (const [entry, value] of [
          ["mixed", 58n],
          ["references", 34n],
          ["relay", 30n],
          ["values", 271n],
          ["windows", 455n],
          ["aliased", 1n],
        ]) {
          assert.equal(run(entry).Integer, both ? value : 0n, entry + " O" + level);
        }
        for (const [entry, enabled, value] of [
          ["find", hasFind, 2n],
          ["large", hasSum, 7n],
        ]) {
          if (enabled) assert.equal(run(entry).Integer, value);
          else assert.throws(() => run(entry), /unavailable/);
        }
      } finally {
        vm.close();
        vm.pump(1);
        assert.equal(vm.stats().occupiedBytes, 0n);
      }
    }
  }
});
