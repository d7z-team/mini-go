import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "vitest";
import { mutableImage, sealImage } from "./support/runtime-vectors.js";
import * as ops from "../../../testdata/asm/generated/ops";
import { InstructionSet } from "../src/vm/instructions";
import { VirtualMachine } from "../src/vm/vm";
import { executeVM, initializeVM } from "./support/vm.js";

const instructions = new InstructionSet([
  {
    spec: ops.RelaySpec,
    execute(f) {
      f.copyFrom([0, 0], [1, 0]);
      assert.ok(f.same([0, 0, [1]], [1, 0, [1]]));
      assert.ok(!f.nilAt([0, 0, [3]]));
      assert.ok(f.sameDynamicType([0, 0, [3]], [1, 0, [3]]));
      for (let i = 0; i < 5; i++) f.setFrom(i, [1, 0, [i]]);
    },
  },
  {
    spec: ops.InspectSpec,
    execute(f) {
      f.write(1, 0, f.read(1, 0) + f.read(0, 0) + f.read(2, 0) * f.bits(3));
      const [re, im] = f.complex([5, 0]);
      const weight = new DataView(new ArrayBuffer(4));
      weight.setUint32(0, Number(f.bits(4)));
      f.setComplex(0, re + weight.getFloat32(0), im);
      f.copyResult(1, 2);
    },
  },
  {
    spec: ops.SumU32Spec,
    execute(f) {
      let total = 0n;
      for (let i = 0; i < f.len(0); i++) total += f.read(0, i);
      f.setBits(0, total);
    },
  },
  {
    spec: ops.MoveU32Spec,
    execute(f) {
      for (let i = 0; i < f.len(1); i++) f.copyFrom([0, i], [1, i]);
      f.setBits(0, BigInt(f.len(1)));
    },
  },
  {
    spec: ops.BumpNSpec,
    execute(f) {
      for (let i = 0; i < f.len(0); i++) f.write(0, i, f.read(0, i, [0]) + f.bits(1), [0]);
    },
  },
  {
    spec: ops.ReplaceByteSpec,
    execute(f) {
      let count = 0n;
      for (let i = 0; i < f.len(0); i++)
        if (f.read(0, i) === f.bits(1)) {
          f.write(0, i, f.bits(2));
          count++;
        }
      f.setBits(0, count);
    },
  },
  {
    spec: ops.MulWideSpec,
    execute(f) {
      const v = f.bits(0) * f.bits(1);
      f.setBits(0, v >> 64n);
      f.setBits(1, v);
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
      for (const i of [2, 3]) f.copyFrom([0, 0, [i]], [1, 0, [i]]);
    },
  },
]);

test("the loader rejects rehashed changes to declarations, descriptors and guards", async () => {
  const bytes = await readFile(new URL("../../../testdata/asm/o2.json", import.meta.url));
  for (const change of [
    (pkg) => pkg.instructions[0].cost++,
    (pkg, code) => (code.descriptors.extension[0].index = pkg.instructions.length),
    (pkg, code) => (code.descriptors.opset[0].ops = [ops.SumU32Spec.key]),
  ]) {
    const image = mutableImage(bytes);
    const pkg = image.packages[image.root].artifact;
    change(pkg, pkg.functions.find((fn) => fn.id === "fn.Mixed").code);
    await assert.rejects(
      VirtualMachine.create(sealImage(image), {}),
      /instruction|contract|guard|operation/i,
    );
  }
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
              assert.throws(() => f.len(0), /invalid instruction borrow/);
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
    for (const mode of ["enabled", "missing", "disabled"]) {
      const vm = await VirtualMachine.create(
        image,
        mode === "disabled" ? { load: { supportedExtensions: [] } } : {},
        undefined,
        mode === "missing" ? undefined : instructions,
      );
      try {
        initializeVM(vm);
        for (const [entry, enabled, fallback] of [
          ["main", 106n, 6n],
          ["mixed", 58n, 0n],
          ["references", 34n, 0n],
          ["relay", 30n, 0n],
          ["values", 271n, 0n],
        ]) {
          assert.equal(
            executeVM(vm, vm.start(entry, [])).roots[0].data.Integer,
            mode === "enabled" ? enabled : fallback,
            entry + " O" + level,
          );
        }
        if (mode === "enabled") {
          for (const entry of ["tooLong", "aliased"]) {
            assert.throws(() => executeVM(vm, vm.start(entry, [])), /limit|overlapping/);
          }
        }
      } finally {
        vm.close();
        vm.pump(1);
        assert.equal(vm.stats().occupiedBytes, 0n);
      }
    }
  }
});
