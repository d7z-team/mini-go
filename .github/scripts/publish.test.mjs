import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import test from "node:test";

import { readRelease } from "../../scripts/release-manifest.mjs";
import { releaseVersion } from "../../scripts/release-version.mjs";
import { gitFixture, run } from "../../scripts/test-helpers.mjs";
import { preflight, publishPackage } from "./publish.mjs";

test("the release candidate must be clean and still at the tip of main after verification", async (t) => {
  const { directory, git, commit } = await gitFixture(t);
  const sha = await commit({ ".gitignore": "build/\n", source: "v1" });
  git("remote", "add", "origin", ".");
  const output = path.join(directory, "build/output");
  await mkdir(path.dirname(output));
  const check = (step, overrides = {}) =>
    spawnSync(
      process.execPath,
      [path.join(import.meta.dirname, "publish.mjs"), step],
      {
        cwd: directory,
        encoding: "utf8",
        env: {
          ...process.env,
          GITHUB_REPOSITORY: "d7z-team/mini-go",
          GITHUB_REF: "refs/heads/main",
          GITHUB_EVENT_NAME: "push",
          RELEASE_SHA: sha,
          GITHUB_SHA: sha,
          GITHUB_OUTPUT: output,
          GITHUB_STEP_SUMMARY: output + "-summary",
          ...overrides,
        },
      },
    );
  const first = check("candidate");
  assert.equal(first.status, 0, first.stderr);
  assert.notEqual(check("candidate", { GITHUB_SHA: "0".repeat(40) }).status, 0);
  await writeFile(path.join(directory, "generated"), "new");
  assert.match(check("candidate").stderr, /\?\? generated/);
  git("add", "generated");
  assert.match(check("candidate").stderr, /A  generated/);
  await commit({ source: "v2" });
  git("checkout", "--detach", sha);
  const stale = check("preflight");
  assert.equal(stale.status, 0, stale.stderr);
  assert.equal(await readFile(output, "utf8"), "current=true\ncurrent=false\n");
});

async function fixture(t) {
  const { directory, commit } = await gitFixture(t);
  const sha = await commit({ ".gitignore": "build/\n" });
  const output = path.join(directory, "build/release");
  await mkdir(output, { recursive: true });
  const release = releaseVersion(directory);
  const { version } = release;
  await writeFile(path.join(output, `mini-go-${version}.crate`), "crate");
  await writeFile(path.join(output, `d7z-team-mini-go-${version}.tgz`), "npm");
  run(
    process.execPath,
    [
      path.resolve(import.meta.dirname, "../../scripts/release-manifest.mjs"),
      output,
      JSON.stringify(release),
      version,
    ],
    directory,
  );
  const { npmIntegrity, crateChecksum, npm } = readRelease(output);
  const writes = [];
  const options = {
    directory,
    env: { RELEASE_SHA: sha, CARGO_REGISTRY_TOKEN: "test" },
    run: (tool, args) => writes.push({ tool, args }),
    wait: async () => {},
  };
  return {
    output,
    directory,
    writes,
    npm,
    options,
    existingCrate: {
      version: { num: version, checksum: crateChecksum, yanked: true },
    },
    existingNpm: { version, dist: { integrity: npmIntegrity } },
    async publish(request) {
      const plan = await preflight(directory, request);
      for (const kind of ["crate", "npm"])
        await publishPackage(kind, plan, { ...options, request });
    },
  };
}

test("unavailable, malformed or conflicting registry data blocks both uploads", async (t) => {
  const f = await fixture(t);
  for (const registry of ["crates.io", "registry.npmjs.org"]) {
    for (const response of [
      new Error("offline"),
      null,
      {},
      { version: "unknown" },
      registry === "crates.io"
        ? { version: { ...f.existingCrate.version, checksum: "different" } }
        : { ...f.existingNpm, dist: { integrity: "different" } },
    ]) {
      await assert.rejects(
        f.publish(async (url) => {
          if (new URL(url).hostname !== registry) return undefined;
          if (response instanceof Error) throw response;
          return response;
        }),
        /offline|Invalid|mismatch/,
      );
    }
  }
  assert.deepEqual(f.writes, []);
});

test("publish only missing packages and wait for the uploaded crate before npm", async (t) => {
  const f = await fixture(t);
  for (const crate of [true, false])
    for (const npm of [true, false]) {
      f.writes.length = 0;
      let polls = 0;
      let npmReads = 0;
      await f.publish(async (url, { allowMissing }) => {
        assert.equal(allowMissing, true);
        if (new URL(url).hostname === "registry.npmjs.org") {
          npmReads++;
          return npm ? f.existingNpm : undefined;
        }
        if (crate) return f.existingCrate;
        if (f.writes.length === 0 || ++polls === 1) return undefined;
        assert.deepEqual(
          f.writes.map((w) => w.tool),
          ["cargo"],
        );
        return f.existingCrate;
      });
      const expected = [];
      if (!crate) expected.push("cargo");
      if (!npm) expected.push("npm");
      assert.deepEqual(
        f.writes.map((w) => w.tool),
        expected,
      );
      assert.equal(npmReads, 1);
      if (!crate) {
        assert.ok(polls > 1);
        assert.ok(
          f.writes[0].args.includes(
            path.join(f.output, "source/playground/runtime-rust/Cargo.toml"),
          ),
        );
      }
      if (!npm) {
        const { args } = f.writes.at(-1);
        assert.equal(args[1], path.join(f.output, f.npm));
        assert.ok(args.includes("--provenance"));
      }
    }
});

test("crate visibility failure stops npm and never retries the upload", async (t) => {
  const f = await fixture(t);
  await assert.rejects(
    f.publish(async () => undefined),
    /did not appear/,
  );
  assert.deepEqual(
    f.writes.map((w) => w.tool),
    ["cargo"],
  );
});

test("a modified package after preflight invalidates the plan before uploading", async (t) => {
  const f = await fixture(t);
  const plan = await preflight(f.directory, async () => undefined);
  await writeFile(path.join(f.output, f.npm), "changed");
  await assert.rejects(
    publishPackage("crate", plan, f.options),
    /do not match/,
  );
  assert.deepEqual(f.writes, []);
});
