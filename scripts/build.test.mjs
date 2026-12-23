import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  copyFile,
  mkdir,
  mkdtemp,
  readFile,
  realpath,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repository = fileURLToPath(new URL("../", import.meta.url));

async function fixture(t) {
  // Make resolves CURDIR physically, including when TMPDIR is a symlink.
  const directory = await realpath(
    await mkdtemp(path.join(tmpdir(), "mini-go-build-")),
  );
  t.after(() => rm(directory, { recursive: true, force: true }));
  const bin = path.join(directory, "tools");
  await mkdir(bin);
  const log = path.join(directory, "commands.jsonl");
  await writeFile(log, "");
  return {
    directory,
    bin,
    env: {
      ...process.env,
      PATH: `${bin}:${process.env.PATH}`,
      COMMAND_LOG: log,
    },
    async commands() {
      return (await readFile(log, "utf8"))
        .trim()
        .split("\n")
        .filter(Boolean)
        .map(JSON.parse);
    },
  };
}

async function makeFixture(t, ...files) {
  const context = await fixture(t);
  // Keep command-line overrides from the parent make out of this project.
  for (const name of [
    "MAKEFLAGS",
    "MAKELEVEL",
    "TEST_PACKAGES",
    "RACE_FLAGS",
    "FUZZ_PACKAGES",
    "FUZZ_SHARD",
    "FUZZ_PATTERN",
  ])
    delete context.env[name];
  for (const name of ["Makefile", ".go-version", ...files]) {
    const target = path.join(context.directory, name);
    await mkdir(path.dirname(target), { recursive: true });
    await copyFile(path.join(repository, name), target);
  }
  const make = (...args) =>
    spawnSync("make", args, {
      cwd: context.directory,
      env: context.env,
      encoding: "utf8",
    });
  return { context, make };
}

async function tool(context, name, body) {
  await writeFile(
    path.join(context.bin, name),
    `#!${process.execPath}
const fs = require('node:fs');
const args = process.argv.slice(2);
fs.appendFileSync(process.env.COMMAND_LOG, JSON.stringify({tool: ${JSON.stringify(name)}, args,
  toolchain: process.env.GOTOOLCHAIN, peer: process.env.MINIGO_RPC_RUST_PEER}) + '\\n');
${body}
`,
    { mode: 0o755 },
  );
}

test("fuzz shards share a stable order and run only matching targets", async (t) => {
  const { context, make } = await makeFixture(t, "scripts/fuzz.sh");
  await tool(
    context,
    "go",
    `
if (args[0] === "list") console.log("example/z\\nexample/a");
if (args.includes("-list")) {
  const pattern = new RegExp(args[args.indexOf("-list") + 1]);
  const names = args[1] === "example/z" ? ["FuzzZ"] : ["FuzzB", "FuzzA"];
  for (const name of names) {
    if (pattern.test(name)) console.log(name);
  }
  console.log("ok   " + args[1]);
}`,
  );
  const list = (...args) => {
    const result = make("fuzz-list", ...args);
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim().split("\n");
  };
  const full = list();
  assert.deepEqual(full, [
    "example/a FuzzA",
    "example/a FuzzB",
    "example/z FuzzZ",
  ]);
  assert.deepEqual(list("FUZZ_SHARD=1/2"), [full[0], full[2]]);
  assert.deepEqual(list("FUZZ_SHARD=2/2"), [full[1]]);
  assert.match(
    make("fuzz-list", "FUZZ_PATTERN=Unknown").stderr,
    /No fuzz targets/,
  );
  assert.match(
    make("fuzz-list", "FUZZ_SHARD=4/4").stderr,
    /No fuzz targets in shard/,
  );
  for (const bad of ["", "0/2", "3/2", "two"])
    assert.match(
      make("fuzz-list", "FUZZ_SHARD=" + bad).stderr,
      /FUZZ_SHARD must/,
    );
  const selected = make(
    "fuzz",
    "FUZZ_PACKAGES=./parser",
    "FUZZ_PATTERN=B|Z",
    "FUZZ_SHARD=2/2",
    "FUZZTIME=2x",
    "FUZZ_PARALLEL=3",
  );
  assert.equal(selected.status, 0, selected.stderr);
  const runs = (await context.commands()).filter(({ args }) =>
    args.includes("-fuzz"),
  );
  assert.deepEqual(
    runs.map(({ args }) => [args[1], args[args.indexOf("-fuzz") + 1]]),
    [["example/z", "^FuzzZ$"]],
  );
  assert.ok(
    runs[0].args.includes("-fuzztime=2x") &&
      runs[0].args.includes("-parallel=3"),
  );
});

test("fuzz propagates package, discovery and mutation failures", async (t) => {
  const context = await fixture(t);
  await tool(
    context,
    "go",
    `
if (args.includes(process.env.FAIL_AT)) process.exit(17);
if (args[0] === "list") console.log("example/a");
if (args.includes("-list")) console.log("FuzzInput");`,
  );
  for (const step of ["list", "-list", "-fuzz"]) {
    const result = spawnSync(
      "bash",
      [path.join(repository, "scripts/fuzz.sh")],
      {
        cwd: context.directory,
        env: { ...context.env, FAIL_AT: step, FUZZ_SHARD: "1/1" },
        encoding: "utf8",
      },
    );
    assert.equal(result.status, 17, result.stderr);
  }
});

test("Make uses the repository toolchain by default and respects overrides", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(context, "go", "");
  delete context.env.GOTOOLCHAIN;
  const version = await readFile(
    path.join(context.directory, ".go-version"),
    "utf8",
  );
  for (const expected of ["go" + version.trim(), "local"]) {
    if (expected === "local") context.env.GOTOOLCHAIN = expected;
    const result = make("_check-identity");
    assert.equal(result.status, 0, result.stderr);
    assert.equal((await context.commands()).at(-1).toolchain, expected);
  }
});

test("Make runs each example separately and reports a failing file", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(context, "go", "");
  await tool(
    context,
    "mini-go",
    "if (args[1] === process.env.FAIL_EXAMPLE) process.exit(1);",
  );
  await mkdir(path.join(context.directory, "examples/demo"), {
    recursive: true,
  });
  const files = ["examples/demo/a.mgo", "examples/demo/b.mgo"];
  for (const name of files)
    await writeFile(path.join(context.directory, name), "package main");
  await mkdir(path.join(context.directory, "bin"));
  await copyFile(
    path.join(context.bin, "mini-go"),
    path.join(context.directory, "bin/mini-go"),
  );
  const result = make("test-examples");
  assert.equal(result.status, 0, result.stderr);
  const runs = (await context.commands()).filter(
    ({ tool }) => tool === "mini-go",
  );
  assert.deepEqual(
    runs.map(({ args }) => args),
    files.map((name) => ["run", name]),
  );
  context.env.FAIL_EXAMPLE = files[0];
  const failed = make("test-examples");
  assert.notEqual(failed.status, 0);
  assert.ok(failed.stdout.includes(files[0]));
});

test("boundary checks distinguish clean scans, violations and scanner errors", async (t) => {
  const context = await fixture(t);
  const script = "scripts/check-boundaries.sh";
  const core = "playground/runtime-rust/src";
  for (const dir of ["scripts", core, "node_modules/example/internal"]) {
    await mkdir(path.join(context.directory, dir), { recursive: true });
  }
  await copyFile(
    path.join(repository, script),
    path.join(context.directory, script),
  );
  await tool(context, "rg", "process.exit(Number(process.env.SCAN_STATUS));");
  await tool(context, "go", "console.log(process.env.PACKAGES);");
  const check = (status, packages = "") =>
    spawnSync("bash", [script], {
      cwd: context.directory,
      env: { ...context.env, SCAN_STATUS: status, PACKAGES: packages },
      encoding: "utf8",
    });
  assert.match(check(1).stderr, /no Rust VM core/);
  await writeFile(path.join(context.directory, core, "vm.rs"), "");
  for (const status of [0, 2, 127]) {
    assert.equal(check(status).status, status || 1);
  }
  const mod = "github.com/d7z-team/mini-go";
  const clean = check(1, `${mod}/runtime|runtime|${mod}/compiler/types`);
  assert.equal(clean.status, 0, clean.stderr);
  const list = (await context.commands()).find(({ tool }) => tool === "go");
  assert.ok(list.args.includes("./..."));
  for (const pkg of [
    `${mod}|minigo|${mod}/rpc`,
    `${mod}/ffi|ffi|${mod}/runtime`,
    `${mod}/newlib|main|`,
  ]) {
    assert.equal(check(1, pkg).status, 1, pkg);
  }
  await mkdir(path.join(context.directory, "newlib/internal"), {
    recursive: true,
  });
  assert.match(check(1).stderr, /newlib\/internal/);
});

test("Make checks the execution image before full fuzzing", async (t) => {
  const { context, make } = await makeFixture(t, "scripts/fuzz.sh");
  await tool(
    context,
    "go",
    `
if (args[0] === "list") console.log("example/parser");
if (args.includes("-list")) console.log("FuzzParse");
if (args.includes("-check-image") && fs.readFileSync("testdata/runtime/" + args.at(-1), "utf8") !== "current") process.exit(1);
`,
  );
  const missing = make("fuzz");
  assert.notEqual(missing.status, 0);
  assert.match(missing.stderr, /run make runtime-execution-image/);
  const image = path.join(
    context.directory,
    "testdata/runtime/execution.json.gz",
  );
  await mkdir(path.dirname(image), { recursive: true });
  await writeFile(image, "stale");
  const stale = make("fuzz");
  assert.notEqual(stale.status, 0);
  assert.match(stale.stderr, /runtime-execution-image/);
  assert.ok(
    !(await context.commands()).some(({ args }) => args.includes("-fuzz")),
  );
  await writeFile(image, "current");
  const full = make("fuzz");
  assert.equal(full.status, 0, full.stderr);
  assert.match(full.stdout, /example\/parser FuzzParse/);
  await rm(image);
  for (const args of [["fuzz-list"], ["fuzz", "FUZZ_PACKAGES=./parser"]]) {
    const result = make(...args);
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /example\/parser FuzzParse/);
  }
});

test("language oracle separates Go toolchain logs from program stderr", async (t) => {
  const context = await fixture(t);
  const corpus = path.join(context.directory, "testdata/syntax/oracle/valid");
  await mkdir(corpus, { recursive: true });
  await writeFile(
    path.join(corpus, "print.mgo"),
    "package main\nfunc main() { println(42) }\n",
  );
  await tool(
    context,
    "go",
    `
console.error("go: downloading " + process.env.GOTOOLCHAIN);
if (args[0] !== "version") {
  fs.writeFileSync(args[args.indexOf("-o") + 1], "#!/bin/sh\\necho 42 >&2\\n", { mode: 0o755 });
}
`,
  );
  await tool(
    context,
    "mini-go",
    'if (args[0] === "run") console.error(process.env.PROGRAM_OUTPUT);',
  );
  const script = path.join(repository, "scripts/language-oracle.sh");
  const compare = (output) =>
    spawnSync("bash", [script, "mini-go", "valid/print.mgo"], {
      cwd: context.directory,
      env: { ...context.env, PROGRAM_OUTPUT: output },
      encoding: "utf8",
    });
  await mkdir(path.join(corpus, "../upstream-go1.22.1"));
  const prepared = spawnSync("bash", [script, "--prepare"], {
    cwd: context.directory,
    env: context.env,
    encoding: "utf8",
  });
  assert.equal(prepared.status, 0, prepared.stderr);
  const versions = (await context.commands()).map((c) => c.toolchain);
  assert.ok(versions.includes("go1.22.1"));
  const match = compare("42");
  const reference = (await context.commands()).find((c) =>
    c.args.includes("build"),
  );
  assert.ok(versions.includes(reference.toolchain));
  assert.ok(reference.args.includes("-buildvcs=false"));
  assert.equal(match.status, 0, match.stderr + match.stdout);
  assert.match(match.stderr, /go: downloading/);
  const mismatch = compare("43");
  assert.equal(mismatch.status, 1);
  assert.match(mismatch.stdout, /^-42\n\+43$/m);
});

test("interop uses Cargo's selected target directory and stops on metadata failure", async (t) => {
  const { context, make } = await makeFixture(t);
  const images = path.join(context.directory, "testdata/runtime");
  await mkdir(images, { recursive: true });
  const stdlib = path.join(images, "stdlib.json.gz");
  await writeFile(stdlib, "prepared fixture");
  context.env.CARGO_TARGET_DIR = path.join(context.directory, "custom target");
  await tool(
    context,
    "cargo",
    `if (args[0] === 'metadata') {
  console.log(JSON.stringify({target_directory: process.env.CARGO_TARGET_DIR}));
  if (process.env.FAIL_METADATA) process.exit(23);
}`,
  );
  await tool(context, "go", "");
  const result = make("test-interop");
  assert.equal(result.status, 0, result.stderr);
  const commands = await context.commands();
  const call = commands.find(
    ({ tool, args }) => tool === "go" && args[0] === "test",
  );
  assert.equal(
    call.peer,
    path.join(context.env.CARGO_TARGET_DIR, "debug/mini-go-rpc-peer-rust"),
  );

  context.env.FAIL_METADATA = "1";
  const failed = make("test-interop");
  assert.notEqual(failed.status, 0);
  assert.equal(
    (await context.commands())
      .slice(commands.length)
      .some(({ tool, args }) => tool === "go" && args[0] === "test"),
    false,
  );
});

test("full test targets consume their own prepared runtime images", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(context, "go", "");
  await tool(context, "npm", "");
  const images = path.join(context.directory, "testdata/runtime");
  await mkdir(images, { recursive: true });
  assert.match(make("test").stderr, /run make runtime-execution-image/);
  const local = make("test", "TEST_PACKAGES=./compiler/constant");
  assert.equal(local.status, 0, local.stderr);
  assert.ok(
    (await context.commands()).some(
      ({ args }) => args[0] === "test" && args.includes("./compiler/constant"),
    ),
  );
  await writeFile(path.join(images, "execution.json.gz"), "current");
  assert.match(make("test-interop").stderr, /run make runtime-stdlib-image/);
  const result = make("test", "test-typescript");
  assert.equal(result.status, 0, result.stderr);
  assert.ok(
    (await context.commands()).some(
      ({ tool, args }) => tool === "npm" && args.includes("test"),
    ),
  );
});

test("race separates default fuzz seeds and honors custom test selection", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(context, "go", "");
  await mkdir(path.join(context.directory, "testdata/runtime"), {
    recursive: true,
  });
  await writeFile(
    path.join(context.directory, "testdata/runtime/execution.json.gz"),
    "current",
  );
  const race = make("race");
  assert.equal(race.status, 0, race.stderr);
  const selected = make(
    "race",
    "TEST_PACKAGES=./compiler/constant",
    "RACE_FLAGS=-run=TestDecimal",
  );
  assert.equal(selected.status, 0, selected.stderr);
  const runs = (await context.commands())
    .filter(({ args }) => args.includes("-race"))
    .map((c) => c.args);
  assert.deepEqual(
    runs
      .filter((args) => args.includes("./..."))
      .map((args) => args[args.indexOf("^Fuzz") - 1])
      .sort(),
    ["-run", "-skip"],
  );
  const custom = runs.filter((args) => args.includes("./compiler/constant"));
  assert.equal(custom.length, 1);
  assert.ok(custom[0].includes("-run=TestDecimal"));
});

test("coverage fails when the function summary cannot be produced", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(
    context,
    "go",
    'if (args.some(arg => arg.startsWith("-func="))) process.exit(42);',
  );
  const result = make("coverage", "TEST_PACKAGES=./parser");
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /Error 42/);
});

test("runtime images are rebuilt when missing or stale and reused when current", async (t) => {
  const { context, make } = await makeFixture(t);
  await tool(
    context,
    "go",
    `
if (args.includes("-check-image")) {
  const filename = "testdata/runtime/" + args.at(-1);
  if (!fs.existsSync(filename) || fs.readFileSync(filename, "utf8") !== "current") process.exit(1);
} else if (args[0] === "generate") {
  const name = args[2].includes("stdlib") ? "stdlib" : "execution";
  fs.mkdirSync("testdata/runtime", { recursive: true });
  fs.writeFileSync("testdata/runtime/" + name + ".json.gz", "current");
}
`,
  );
  await mkdir(path.join(context.directory, "testdata/runtime"), {
    recursive: true,
  });
  const oldImage = path.join(
    context.directory,
    "testdata/runtime/execution.json.gz",
  );
  await writeFile(oldImage, "stale");
  const prepared = make("runtime-images");
  assert.equal(prepared.status, 0, prepared.stderr);
  for (const file of ["execution", "stdlib"])
    assert.equal(
      await readFile(
        path.join(context.directory, "testdata/runtime", file + ".json.gz"),
        "utf8",
      ),
      "current",
    );
  const before = (await context.commands()).length;
  const again = make("runtime-images");
  assert.equal(again.status, 0, again.stderr);
  assert.ok(
    !(await context.commands())
      .slice(before)
      .some(({ args }) => args[0] === "generate"),
  );
});

test("pack-typescript builds a package in a tree without test images", async (t) => {
  const { context, make } = await makeFixture(t);
  await mkdir(path.join(context.directory, "playground/runtime-typescript"), {
    recursive: true,
  });
  await tool(
    context,
    "go",
    'if (args.includes("-check-image")) process.exit(1);',
  );
  await tool(
    context,
    "npm",
    `
if (args.includes("build")) fs.writeFileSync("playground/runtime-typescript/dist", "package");
if (args[0] === "pack" && !fs.existsSync("dist")) process.exit(1);`,
  );
  const result = make("pack-typescript");
  assert.equal(result.status, 0, result.stderr);
  const pack = (await context.commands()).find(
    ({ args }) => args[0] === "pack",
  );
  assert.ok(pack.args.includes(path.join(context.directory, "build/npm")));
});

test("clean removes build products and preserves the shared cache", async (t) => {
  const { context, make } = await makeFixture(t);
  for (const name of ["build/result", ".cache/retained"]) {
    const file = path.join(context.directory, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, "fixture");
  }
  const result = make("clean");
  assert.equal(result.status, 0, result.stderr);
  assert.equal(
    await readFile(path.join(context.directory, ".cache/retained"), "utf8"),
    "fixture",
  );
  await assert.rejects(readFile(path.join(context.directory, "build/result")), {
    code: "ENOENT",
  });
});
