import { execFileSync } from "node:child_process";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";

export function run(command, args, cwd) {
  return execFileSync(command, args, {
    cwd,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "Mini-Go Test",
      GIT_AUTHOR_EMAIL: "test@example.invalid",
      GIT_COMMITTER_NAME: "Mini-Go Test",
      GIT_COMMITTER_EMAIL: "test@example.invalid",
    },
  }).trim();
}

export async function gitFixture(t) {
  const directory = await mkdtemp(path.join(tmpdir(), "mini-go-git-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const git = (...args) => run("git", args, directory);
  git("init", "-q", "-b", "main");
  return {
    directory,
    git,
    async commit(files) {
      for (const [name, data] of Object.entries(files)) {
        const file = path.join(directory, name);
        await mkdir(path.dirname(file), { recursive: true });
        if (data === null) await rm(file);
        else await writeFile(file, data);
      }
      git("add", "-A");
      git("commit", "-qm", "fixture");
      return git("rev-parse", "HEAD");
    },
  };
}
