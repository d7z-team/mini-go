import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import path from "node:path";
import test from "node:test";

import { releaseVersion } from "../../scripts/release-version.mjs";
import { gitFixture } from "../../scripts/test-helpers.mjs";
import { planRelease } from "./release-plan.mjs";

async function releaseFixture(t) {
  const { directory, git, commit } = await gitFixture(t);
  const fixture = { directory, git, npm: [], crates: [], requests: [] };
  fixture.commit = async (files) => {
    await commit(files);
    git("update-ref", "refs/remotes/origin/main", "HEAD");
    fixture.release = releaseVersion(directory);
    fixture.event = {
      repository: { full_name: "d7z-team/mini-go" },
      ref: "refs/heads/main",
      after: fixture.release.commit,
      deleted: false,
    };
    return fixture.release;
  };
  fixture.request = async (url) => {
    fixture.requests.push(url);
    if (url.startsWith("https://registry.npmjs.org/")) {
      return {
        versions: Object.fromEntries(
          fixture.npm.map((version) => [version, {}]),
        ),
      };
    }
    if (url.startsWith("https://crates.io/")) {
      const page = Number(new URL(url).searchParams.get("seek") ?? 0);
      return {
        versions: fixture.crates[page].map((num) => ({ num })),
        meta: {
          next_page:
            page + 1 < fixture.crates.length ? `?seek=${page + 1}` : null,
        },
      };
    }
    throw new Error(`Unexpected request ${url}`);
  };
  fixture.plan = (options = {}) =>
    planRelease({
      directory,
      repository: "d7z-team/mini-go",
      event: fixture.event,
      eventName: "push",
      request: fixture.request,
      ...options,
    });
  fixture.base = await fixture.commit({
    "main.go": "package main\n",
    "README.md": "guide\n",
  });
  fixture.npm = [fixture.base.version];
  fixture.crates = [[fixture.base.version]];
  return fixture;
}

test("only trusted current main candidates reach registry planning", async (t) => {
  const fixture = await releaseFixture(t);
  const event = structuredClone(fixture.event);
  for (const override of [
    { ref: "refs/heads/topic" },
    { deleted: true },
    { repository: { full_name: "fork/mini-go" } },
  ]) {
    fixture.event = {
      ...event,
      ...override,
    };
    assert.equal((await fixture.plan()).publish, false);
  }
  fixture.event = event;
  assert.equal(
    (await fixture.plan({ eventName: "pull_request" })).publish,
    false,
  );
  assert.equal(
    (await fixture.plan({ repository: "fork/mini-go" })).publish,
    false,
  );
  assert.equal(fixture.requests.length, 0);
  await fixture.commit({ "README.md": "next\n" });
  await assert.rejects(fixture.plan({ event }), /Checkout does not match/);
  fixture.git("checkout", "--detach", fixture.base.commit);
  fixture.event = event;
  assert.match((await fixture.plan()).reason, /superseded/);
  fixture.event = {
    ...event,
    after: "bad",
  };
  await assert.rejects(fixture.plan(), /Invalid release commit/);
});

test("release planning rejects uncommitted inputs before querying registries", async (t) => {
  const fixture = await releaseFixture(t);
  await writeFile(path.join(fixture.directory, "main.go"), "package dirty\n");
  await assert.rejects(fixture.plan(), /clean worktree/);
  assert.equal(fixture.requests.length, 0);
});

test("planning compares the published tree across documentation commits and reverts", async (t) => {
  const fixture = await releaseFixture(t);
  await fixture.commit({
    "docs/reference/packages/io.md": "# io\n",
    ".agents/skills/minigo-verify/SKILL.md": "guide\n",
  });
  assert.equal((await fixture.plan()).publish, false);
  await fixture.commit({ "main.go": "package changed\n" });
  await fixture.commit({ "README.md": "updated\n" });
  const plan = await fixture.plan();
  assert.equal(plan.publish, true);
  assert.equal(plan.base, fixture.base.commit);
  assert.deepEqual(plan.changed, ["main.go"]);
  await fixture.commit({ "main.go": "package main\n" });
  assert.equal((await fixture.plan()).publish, false);
});

test("executable changes in documentation and skill directories require validation for release", async (t) => {
  const fixture = await releaseFixture(t);
  const script = ".agents/skills/minigo-verify/scripts/verify.sh";
  await fixture.commit({ [script]: "exit 0\n", "docs/tool.js": "run()\n" });
  const plan = await fixture.plan();
  assert.equal(plan.publish, true);
  assert.deepEqual(plan.changed, [script, "docs/tool.js"]);
});

test("registry versions handle first, partial, repeated and paginated publication", async (t) => {
  const fixture = await releaseFixture(t);
  const target = await fixture.commit({ "README.md": "next guide\n" });
  const first = await fixture.plan({ request: async () => undefined });
  assert.equal(first.publish, true);
  assert.match(first.reason, /No common/);
  for (const [npm, crates] of [
    [[target.version], []],
    [[], [target.version]],
  ]) {
    fixture.npm = [fixture.base.version, ...npm];
    fixture.crates = [[fixture.base.version, ...crates]];
    const plan = await fixture.plan();
    assert.equal(plan.publish, true);
    assert.equal(plan.version, target.version);
  }
  fixture.npm = [target.version];
  assert.equal((await fixture.plan()).publish, false);
  fixture.npm = [fixture.base.version, "0.0.10"];
  fixture.crates = [["0.0.10"], [fixture.base.version]];
  assert.equal((await fixture.plan()).base, fixture.base.commit);
  assert.ok(fixture.requests.some((url) => url.endsWith("?seek=1")));
});

test("published identities must match the candidate history", async (t) => {
  const fixture = await releaseFixture(t);
  await fixture.commit({ "main.go": "package changed\n" });
  for (const version of [
    `0.0.999-git.g${fixture.base.shortCommit}`,
    "0.0.1-git.g0000000",
  ]) {
    fixture.npm = [version];
    fixture.crates = [[version]];
    await assert.rejects(fixture.plan(), /Published commit/);
  }
  const candidate = fixture.release;
  fixture.git("checkout", "--detach", fixture.base.commit);
  const other = await fixture.commit({ "side.rs": "fn side() {}" });
  fixture.npm = [other.version];
  fixture.crates = [[other.version]];
  fixture.git("checkout", "main");
  fixture.git("update-ref", "refs/remotes/origin/main", "HEAD");
  fixture.release = candidate;
  fixture.event.after = candidate.commit;
  await assert.rejects(fixture.plan());
});

test("registry failures cannot become an empty publication baseline", async (t) => {
  const fixture = await releaseFixture(t);
  await fixture.commit({ "main.go": "package changed\n" });
  for (const host of ["registry.npmjs.org", "crates.io"]) {
    await assert.rejects(
      fixture.plan({
        request: async (url) => {
          if (new URL(url).hostname === host) throw new Error("request failed");
          return fixture.request(url);
        },
      }),
      /request failed/,
    );
    await assert.rejects(
      fixture.plan({
        request: async (url) => {
          return new URL(url).hostname === host ? {} : fixture.request(url);
        },
      }),
      /Invalid/,
    );
  }
  await assert.rejects(
    fixture.plan({
      request: async (url, { allowMissing }) => {
        if (url.endsWith("?seek=1")) {
          if (allowMissing) return undefined;
          throw new Error("HTTP 404");
        }
        return url.startsWith("https://crates.io/")
          ? { versions: [], meta: { next_page: "?seek=1" } }
          : fixture.request(url);
      },
    }),
    /HTTP 404/,
  );
  await assert.rejects(
    fixture.plan({
      request: async (url) => {
        return url.startsWith("https://crates.io/")
          ? { versions: [], meta: { next_page: "?per_page=100" } }
          : fixture.request(url);
      },
    }),
    /Repeated/,
  );
});
