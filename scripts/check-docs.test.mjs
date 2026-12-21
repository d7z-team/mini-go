import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { writeFile } from "node:fs/promises";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { gitFixture } from "./test-helpers.mjs";

const script = fileURLToPath(new URL("./check-docs.mjs", import.meta.url));

test("documentation checks resolve headings, references and local skill links", async (t) => {
  const { directory, commit } = await gitFixture(t);
  const check = () =>
    spawnSync(process.execPath, [script], { cwd: directory, encoding: "utf8" });
  const skill = ".agents/skills/demo/SKILL.md";
  await commit({
    "README.md": [
      "[用法](guide.md#中文-api-1)",
      "[other]: guide.md#%E4%B8%AD%E6%96%87-api",
      "[outside](https://example.com/)",
      "~~~md",
      "[example](missing.md)",
      "~~~",
      "    [example](missing.md)",
      "`[example](missing.md)`",
    ].join("\n"),
    "guide.md": "# 中文 `API`\n## 中文 API\n",
    [skill]:
      "---\nname: demo\ndescription: 处理示例输入\n---\n[指南](../../../guide.md)\n",
  });
  const ok = check();
  assert.equal(ok.status, 0, ok.stderr);

  await writeFile(
    path.join(directory, "new.md"),
    "[x](guide.md#unknown)\n[y]: missing.md\n[escape](../)\n",
  );
  await writeFile(
    path.join(directory, skill),
    "---\nname: wrong\ndescription:  \n---\n",
  );
  const invalid = check();
  assert.equal(invalid.status, 1);
  assert.match(invalid.stderr, /new.md:1: unknown heading/);
  assert.match(invalid.stderr, /new.md:2: invalid local path/);
  assert.match(invalid.stderr, /new.md:3: invalid local path/);
  assert.match(invalid.stderr, /skill name/);
  assert.match(invalid.stderr, /skill description/);
  await commit({
    [skill]: null,
    ".agents/skills/SKILL.md": "# Misplaced",
    ".agents/skills/demo/notes.md": "# More",
  });
  const misplaced = check();
  assert.match(misplaced.stderr, /missing skill entry/);
  assert.match(misplaced.stderr, /expected .agents\/skills\/<name>\/SKILL.md/);
});
