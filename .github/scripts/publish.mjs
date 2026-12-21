import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { readRelease } from "../../scripts/release-manifest.mjs";
import { releaseVersion } from "../../scripts/release-version.mjs";
import { hasCrate, hasNpm } from "./registry.mjs";

function currentCandidate(directory, env) {
  const sha = env.RELEASE_SHA;
  if (
    env.GITHUB_REPOSITORY !== "d7z-team/mini-go" ||
    env.GITHUB_EVENT_NAME !== "push" ||
    env.GITHUB_REF !== "refs/heads/main" ||
    !/^[a-f0-9]{40}$/.test(sha) ||
    sha !== env.GITHUB_SHA
  )
    throw new Error("Untrusted release candidate");

  const git = (...args) =>
    execFileSync("git", args, { cwd: directory, encoding: "utf8" }).trim();
  if (git("rev-parse", "HEAD") !== sha)
    throw new Error("Checkout does not match release candidate");
  execFileSync("bash", [path.join(import.meta.dirname, "check-worktree.sh")], {
    cwd: directory,
    stdio: "inherit",
  });
  git("fetch", "--quiet", "--no-tags", "origin", "main");
  return git("rev-parse", "origin/main") === sha;
}

export async function preflight(directory, request) {
  const { commit, version, crateChecksum, npmIntegrity } = readRelease(
    path.join(directory, "build/release"),
  );
  const expected = releaseVersion(directory);
  if (commit !== expected.commit || version !== expected.version)
    throw new Error("Release manifest does not match checkout");
  const plan = { commit, version, crateChecksum, npmIntegrity };
  // Finish both reads before acquiring credentials or attempting the first write.
  const [crate, npm] = await Promise.all([
    hasCrate(plan, request),
    hasNpm(plan, request),
  ]);
  return { ...plan, crate: !crate, npm: !npm };
}

export async function publishPackage(
  kind,
  plan,
  {
    directory = process.cwd(),
    request,
    run = execFileSync,
    wait = sleep,
    env = process.env,
  } = {},
) {
  const output = path.join(directory, "build/release");
  const release = readRelease(output);
  if (
    release.commit !== env.RELEASE_SHA ||
    plan.commit !== release.commit ||
    plan.version !== release.version ||
    plan.crateChecksum !== release.crateChecksum ||
    plan.npmIntegrity !== release.npmIntegrity ||
    typeof plan.crate !== "boolean" ||
    typeof plan.npm !== "boolean"
  )
    throw new Error("Publication plan does not match verified artifacts");

  const options = { cwd: directory, stdio: "inherit", env };
  if (kind === "crate") {
    if (!plan.crate) return;
    if (!env.CARGO_REGISTRY_TOKEN) throw new Error("Missing crates.io token");
    const manifest = path.join(
      output,
      "source/playground/runtime-rust/Cargo.toml",
    );
    run(
      "cargo",
      ["publish", "--manifest-path", manifest, "--locked", "-p", "mini-go"],
      options,
    );
    for (let attempt = 0; attempt < 30; attempt++) {
      if (attempt) await wait(2000);
      if (await hasCrate(plan, request)) return;
    }
    throw new Error(`mini-go ${plan.version} did not appear on crates.io`);
  }
  if (kind !== "npm") throw new Error("Unknown publication target");
  // A successful npm publish is authoritative while registry replicas catch up.
  if (plan.npm)
    run(
      "npm",
      [
        "publish",
        path.join(output, release.npm),
        "--tag",
        "git",
        "--access",
        "public",
        "--provenance",
        "--fetch-retries=0",
      ],
      options,
    );
}

if (import.meta.main) {
  try {
    const [step] = process.argv.slice(2);
    const { GITHUB_OUTPUT, GITHUB_STEP_SUMMARY, PUBLISH_PLAN } = process.env;
    if (step === "candidate" || step === "preflight") {
      const current = currentCandidate(process.cwd(), process.env);
      appendFileSync(GITHUB_OUTPUT, `current=${current}\n`);
      if (!current) {
        appendFileSync(
          GITHUB_STEP_SUMMARY,
          "A newer main commit superseded this candidate.\n",
        );
      } else if (step === "preflight") {
        const plan = await preflight(process.cwd());
        appendFileSync(
          GITHUB_OUTPUT,
          `crate=${plan.crate}\nplan=${JSON.stringify(plan)}\n`,
        );
      }
    } else {
      const plan = JSON.parse(PUBLISH_PLAN);
      await publishPackage(step, plan);
      if (step === "npm") {
        const { version, crateChecksum, npmIntegrity } = plan;
        appendFileSync(
          GITHUB_STEP_SUMMARY,
          [
            "### Published packages",
            "",
            `- [mini-go ${version}](https://crates.io/crates/mini-go/${version}) (${plan.crate ? "published" : "reused"}) \`${crateChecksum}\``,
            `- [@d7z-team/mini-go@${version}](https://www.npmjs.com/package/@d7z-team/mini-go/v/${version}) (${plan.npm ? "published" : "reused"}, git tag) \`${npmIntegrity}\``,
            "",
          ].join("\n"),
        );
      }
    }
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
