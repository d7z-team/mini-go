#!/usr/bin/env node

import { execFileSync, spawnSync } from "node:child_process";
import { appendFileSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import process from "node:process";
import { isDocumentation } from "../../scripts/documentation.mjs";
import { requestJSON } from "./http.mjs";

export function classifyChanges(directory, base, target) {
  const paths = execFileSync(
    "git",
    [
      "-C",
      directory,
      "diff",
      "--no-renames",
      "--name-only",
      "-z",
      base,
      target,
    ],
    { encoding: "utf8" },
  ).split("\0");
  return {
    code: paths.filter((name) => name && !isDocumentation(name)),
    reference: paths.some((name) => name.startsWith("docs/reference/")),
  };
}

export async function planCI({
  directory,
  repository,
  workflow,
  branch,
  eventName,
  event,
  request = requestJSON,
}) {
  const git = (...args) =>
    execFileSync("git", ["-C", directory, ...args], {
      encoding: "utf8",
    }).trim();
  const target = git("rev-parse", "HEAD");
  let base;
  let compared = target;
  if (eventName === "pull_request") {
    const { base: source, head } = event.pull_request ?? {};
    if (![source?.sha, head?.sha].every((sha) => /^[a-f0-9]{40}$/.test(sha)))
      throw new Error("Invalid PR commit identity");
    compared = head.sha;
    base = git("merge-base", source.sha, head.sha);
  } else if (["push", "schedule", "workflow_dispatch"].includes(eventName)) {
    if (!/^[\w.-]+\.yml$/.test(workflow))
      throw new Error("Invalid workflow filename");
    // Successful doc-only runs can advance the baseline because their code tree is unchanged.
    // Failed/cancelled runs cannot certify the next documentation-only commit.
    for (let page = 1; !base; page++) {
      const query = new URLSearchParams({
        branch,
        status: "success",
        per_page: "100",
        page: String(page),
      });
      if (eventName === "push") query.set("event", "push");
      const data = await request(
        `https://api.github.com/repos/${repository}/actions/workflows/${workflow}/runs?${query}`,
        {
          headers: { Authorization: `Bearer ${process.env.GH_TOKEN}` },
        },
      );
      if (!Array.isArray(data?.workflow_runs))
        throw new Error("Invalid workflow history response");
      for (const run of data.workflow_runs) {
        if (
          run.status !== "completed" ||
          run.conclusion !== "success" ||
          run.head_branch !== branch ||
          (eventName === "push" && run.event !== "push")
        )
          continue;
        if (!/^[a-f0-9]{40}$/.test(run.head_sha))
          throw new Error("Invalid CI commit identity");
        const ancestor = spawnSync("git", [
          "-C",
          directory,
          "merge-base",
          "--is-ancestor",
          run.head_sha,
          target,
        ]);
        // Old rewritten histories may no longer be available; they cannot be used as a baseline.
        if (ancestor.status === 0) {
          base = run.head_sha;
          break;
        }
        if (ancestor.error) throw ancestor.error;
      }
      if (data.workflow_runs.length < 100) break;
    }
  } else {
    throw new Error(`Unsupported CI event: ${eventName}`);
  }
  if (!base)
    return {
      changed: true,
      checkReference: false,
      reason: "No successful ancestor run; full validation required",
    };
  const { code: files, reference } = classifyChanges(directory, base, compared);
  // The full Go job already checks generated documentation during lint.
  const checkReference =
    workflow === "publish.yml" && !files.length && reference;
  return {
    changed: files.length > 0,
    checkReference,
    base,
    target: compared,
    files,
    reason: files.length
      ? "Non-document changes require validation"
      : checkReference
        ? "Verify generated standard library documentation"
        : "Code is unchanged; skip expensive jobs",
  };
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  try {
    const plan = await planCI({
      directory: process.cwd(),
      repository: process.env.GITHUB_REPOSITORY,
      workflow: process.env.CI_WORKFLOW,
      branch: process.env.CI_BRANCH,
      eventName: process.env.GITHUB_EVENT_NAME,
      event: JSON.parse(readFileSync(process.env.GITHUB_EVENT_PATH, "utf8")),
    });
    console.log(JSON.stringify(plan, null, 2));
    if (process.env.GITHUB_OUTPUT)
      appendFileSync(
        process.env.GITHUB_OUTPUT,
        `changed=${plan.changed}\ncheck_reference=${plan.checkReference}\n`,
      );
    if (process.env.GITHUB_STEP_SUMMARY)
      appendFileSync(
        process.env.GITHUB_STEP_SUMMARY,
        `### CI changes\n\n${plan.reason}\n`,
      );
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
