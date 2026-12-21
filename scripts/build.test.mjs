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

async function tool(context, name, body) {
  await writeFile(
    path.join(context.bin, name),
    `#!${process.execPath}
const fs = require('node:fs');
const args = process.argv.slice(2);
fs.appendFileSync(process.env.COMMAND_LOG, JSON.stringify({tool: ${JSON.stringify(name)}, args,
  peer: process.env.MINIGO_RPC_RUST_PEER}) + '\\n');
${body}
`,
    { mode: 0o755 },
  );
}

test("fuzz discovers packages and functions, applies filtering and propagates failures", async (t) => {
  for (const scenario of [
    "run",
    "list",
    "filtered",
    "empty",
    "list-failure",
    "discovery-failure",
    "run-failure",
  ]) {
    await t.test(scenario, async (t) => {
      const context = await fixture(t);
      context.env.SCENARIO = scenario;
      context.env.FUZZTIME = "2x";
      context.env.FUZZ_PARALLEL = "1";
      context.env.FUZZ_PATTERN = scenario === "filtered" ? "Added" : "^Fuzz";
      await tool(
        context,
        "go",
        `
const scenario = process.env.SCENARIO;
if (args[0] === 'list') {
  if (scenario === 'list-failure') process.exit(7);
  console.log('example/first\\nexample/new-package');
} else if (args.includes('-list')) {
  if (scenario === 'discovery-failure') process.exit(9);
  const name = args[1] === 'example/first' ? 'Fuzz' : 'FuzzAdded';
  if (scenario !== 'empty' && new RegExp(args[args.indexOf('-list') + 1]).test(name)) console.log(name);
  console.log('ok  ' + args[1]);
} else if (args.includes('-fuzz') && scenario === 'run-failure') process.exit(11);
`,
      );
      const result = spawnSync(
        "bash",
        [
          path.join(repository, "scripts/fuzz.sh"),
          ...(scenario === "list" ? ["--list"] : []),
          "./...",
        ],
        {
          cwd: context.directory,
          env: context.env,
          encoding: "utf8",
        },
      );
      const commands = await context.commands();
      const runs = commands.filter(({ args }) => args.includes("-fuzz"));
      if (["run", "list", "filtered"].includes(scenario)) {
        assert.equal(result.status, 0, result.stderr);
        assert.match(result.stdout, /example\/new-package FuzzAdded/);
        const expected =
          scenario === "list"
            ? []
            : scenario === "filtered"
              ? ["^FuzzAdded$"]
              : ["^Fuzz$", "^FuzzAdded$"];
        assert.deepEqual(
          runs.map(({ args }) => args[args.indexOf("-fuzz") + 1]),
          expected,
        );
        for (const { args } of runs) {
          assert.ok(args.includes("-fuzztime=2x"));
          assert.ok(args.includes("-parallel=1"));
        }
      } else {
        assert.equal(
          result.status,
          {
            empty: 1,
            "list-failure": 7,
            "discovery-failure": 9,
            "run-failure": 11,
          }[scenario],
        );
        if (scenario === "empty")
          assert.match(result.stderr, /No fuzz targets/);
        assert.equal(runs.length, scenario === "run-failure" ? 1 : 0);
      }
    });
  }
});

test("Make checks the execution image before full fuzzing", async (t) => {
  const context = await fixture(t);
  await mkdir(path.join(context.directory, "scripts"));
  for (const file of ["Makefile", "scripts/fuzz.sh"]) {
    await copyFile(path.join(repository, file), path.join(context.directory, file));
  }
  await tool(context, "go", `
if (args[0] === "list") console.log("example/parser");
if (args.includes("-list")) console.log("FuzzParse");
if (args.includes("-check-image") && fs.readFileSync("testdata/runtime/" + args.at(-1), "utf8") !== "current") process.exit(1);
`);
  const make = (...args) =>
    spawnSync("make", args, {
      cwd: context.directory,
      env: context.env,
      encoding: "utf8",
    });
  const missing = make("fuzz");
  assert.notEqual(missing.status, 0);
  assert.match(missing.stderr, /run make runtime-execution-image/);
  const image = path.join(context.directory, "testdata/runtime/execution.json.gz");
  await mkdir(path.dirname(image), { recursive: true });
  await writeFile(image, "stale");
  const stale = make("fuzz");
  assert.notEqual(stale.status, 0);
  assert.match(stale.stderr, /runtime-execution-image/);
  assert.ok(!(await context.commands()).some(({ args }) => args.includes("-fuzz")));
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
if (args.includes("run")) {
  console.error("42");
} else {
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
  const match = compare("42");
  assert.equal(match.status, 0, match.stderr + match.stdout);
  assert.match(match.stderr, /go: downloading/);
  const mismatch = compare("43");
  assert.equal(mismatch.status, 1);
  assert.match(mismatch.stdout, /^-42\n\+43$/m);
});

test("Make consumes prepared artifacts and uses Cargo's target directory for peers", async (t) => {
  const context = await fixture(t);
  await copyFile(
    path.join(repository, "Makefile"),
    path.join(context.directory, "Makefile"),
  );
  const images = path.join(context.directory, "testdata/runtime");
  await mkdir(images, { recursive: true });
  const stdlib = path.join(images, "stdlib.json.gz");
  const execution = path.join(images, "execution.json.gz");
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
  await tool(context, "npm", "");
  const make = (...args) =>
    spawnSync("make", args, {
      cwd: context.directory,
      env: context.env,
      encoding: "utf8",
    });
  const result = make("test-interop");
  assert.equal(result.status, 0, result.stderr);
  const commands = await context.commands();
  const identity = commands.find(({ args }) =>
    args.includes("compiler-identity"),
  );
  assert.ok(identity.args.includes("-check"));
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
  delete context.env.FAIL_METADATA;

  await rm(stdlib);
  await writeFile(execution, "prepared fixture");
  const missing = make("test-interop");
  assert.notEqual(missing.status, 0);
  assert.match(missing.stderr, /run make runtime-stdlib-image/);
  for (const target of ["test", "test-typescript"]) {
    const result = make(target);
    assert.equal(result.status, 0, result.stderr);
  }
  const npmCommands = (await context.commands()).filter(({ tool }) => tool === "npm");
  assert.deepEqual(npmCommands.map(({ args }) => args.slice(2)), [
    ["run", "build"],
    ["run", "lint:static"],
    ["test"],
  ]);
  const beforeRace = (await context.commands()).length;
  const race = make("race");
  assert.equal(race.status, 0, race.stderr);
  const selectedRace = make("race", "TEST_PACKAGES=./compiler/constant", "RACE_FLAGS=-run=TestDecimal");
  assert.equal(selectedRace.status, 0, selectedRace.stderr);
  const raceRuns = (await context.commands()).slice(beforeRace)
    .filter(({ tool, args }) => tool === "go" && args[0] === "test");
  assert.deepEqual(raceRuns.map(({ args }) => args.slice(2)), [
    ["-timeout=10m", "-p=1", "-skip", "^Fuzz", "./..."],
    ["-timeout=10m", "-p=1", "-run", "^Fuzz", "./..."],
    ["-run=TestDecimal", "./compiler/constant"],
  ]);
  await rm(execution);
  assert.match(make("test").stderr, /run make runtime-execution-image/);
  const local = make("test", "TEST_PACKAGES=./compiler/constant");
  assert.equal(local.status, 0, local.stderr);
  const benchmark = make("bench-rust");
  assert.equal(benchmark.status, 0, benchmark.stderr);
  assert.ok(
    (await context.commands()).some(
      ({ tool, args }) => tool === "go" && args[0] === "test" && args.includes("./compiler/constant"),
    ),
  );
});

test("Make packs TypeScript without runtime test images and preserves shared caches", async (t) => {
  const context = await fixture(t);
  await copyFile(
    path.join(repository, "Makefile"),
    path.join(context.directory, "Makefile"),
  );
  for (const name of [
    "build/result",
    ".cache/retained",
  ]) {
    const file = path.join(context.directory, name);
    await mkdir(path.dirname(file), { recursive: true });
    await writeFile(file, "fixture");
  }
  await mkdir(path.join(context.directory, "playground/runtime-typescript"), {
    recursive: true,
  });
  await tool(context, "go", `
if (args.includes("-check-image")) {
  const filename = "testdata/runtime/" + args.at(-1);
  if (!fs.existsSync(filename) || fs.readFileSync(filename, "utf8") !== "current") process.exit(1);
} else if (args[0] === "generate") {
  const name = args[2].includes("stdlib") ? "stdlib" : "execution";
  fs.mkdirSync("testdata/runtime", { recursive: true });
  fs.writeFileSync("testdata/runtime/" + name + ".json.gz", "current");
}
`);
  await tool(context, "npm", "");
  await mkdir(path.join(context.directory, "testdata/runtime"), { recursive: true });
  const oldImage = path.join(context.directory, "testdata/runtime/execution.json.gz");
  await writeFile(oldImage, "stale");
  const runtimeImages = spawnSync("make", ["runtime-images", "runtime-images"], {
    cwd: context.directory,
    env: context.env,
    encoding: "utf8",
  });
  assert.equal(runtimeImages.status, 0, runtimeImages.stderr);
  assert.deepEqual(
    (await context.commands())
      .filter(({ tool, args }) => tool === "go" && args[0] === "generate")
      .map(({ args }) => args[2]),
    ["runtime-vectors ", "runtime-stdlib-vectors "],
  );
  assert.equal(await readFile(oldImage, "utf8"), "current");
  const verified = spawnSync("make", ["runtime-images"], {
    cwd: context.directory,
    env: context.env,
    encoding: "utf8",
  });
  assert.equal(verified.status, 0, verified.stderr);
  assert.equal((await context.commands()).filter(({ args }) => args[0] === "generate").length, 2);
  const result = spawnSync("make", ["pack-typescript", "clean"], {
    cwd: context.directory,
    env: context.env,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  const allCommands = await context.commands();
  const commands = allCommands.filter(
    ({ tool }) => tool === "npm",
  );
  assert.deepEqual(
    commands.map(({ args }) => args),
    [
      ["--prefix", "playground/runtime-typescript", "run", "build"],
      [
        "pack",
        "--ignore-scripts",
        "--pack-destination",
        path.join(context.directory, "build/npm"),
      ],
    ],
  );
  assert.equal(
    await readFile(path.join(context.directory, ".cache/retained"), "utf8"),
    "fixture",
  );
  await assert.rejects(readFile(path.join(context.directory, "build/result")), {
    code: "ENOENT",
  });
});
