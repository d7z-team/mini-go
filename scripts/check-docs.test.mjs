import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { writeFile } from "node:fs/promises";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { isDocumentation } from "./documentation.mjs";
import { gitFixture } from "./test-helpers.mjs";

const script = fileURLToPath(new URL("./check-docs.mjs", import.meta.url));

test("documentation classification uses suffixes and payload directories", () => {
  for (const name of [
    "README.md",
    "new/guide.MD",
    "guide.mdx",
    "guide.rst",
    "docs/reference/packages/io.md",
    ".agents/skills/minigo-verify/SKILL.md",
    "testdata/README_zh.md",
  ]) {
    assert.equal(isDocumentation(name), true, name);
  }
  for (const name of [
    "main.go",
    "docs/reference/check.sh",
    ".agents/skills/minigo-verify/scripts/test.sh",
    "LICENSE",
    "testdata/input.md",
    "compiler/testdata/input.rst",
    "tests/fixtures/page.mdx",
    "assets/page.md",
  ]) {
    assert.equal(isDocumentation(name), false, name);
  }
});

test("documentation checks resolve headings, references and local skill links", async (t) => {
  const { directory, commit } = await gitFixture(t);
  const check = () =>
    spawnSync(process.execPath, [script], { cwd: directory, encoding: "utf8" });
  const skill = ".agents/skills/demo/SKILL.md";
  await commit({
    ".gitignore": "local.md\n",
    "README.md": [
      "[用法](guide.md#中文-api-1)",
      "[技能](.agents/skills/)",
      "[输入](testdata/sample.md)",
      "[`示例`][Other  Guide]",
      "[![CI][badge]][ci]",
      "[other guide]: guide.md#%E4%B8%AD%E6%96%87-api",
      "[badge]: https://example.com/badge.svg",
      "[ci]: https://example.com/ci",
      "[outside](https://example.com/)",
      "~~~md",
      "[example](missing.md)",
      "~~~",
      "    [example](missing.md)",
      "`[example](missing.md)` and `[example][missing]`",
    ].join("\n"),
    "guide.md": "# 中文 `API`\n## 中文 API\n",
    "testdata/sample.md": "[example](missing.md)\n",
    "testdata/README.md": "[示例](sample.md)\n",
    [skill]:
      "---\nname: demo\ndescription: 处理示例输入\n---\n[指南](../../../guide.md)\n",
  });
  const ok = check();
  assert.equal(ok.status, 0, ok.stderr);

  await writeFile(path.join(directory, "local.md"), "# 临时生成\n");
  await writeFile(
    path.join(directory, "new.md"),
    "[x](guide.md#unknown)\n[y]: missing.md\n[escape](../)\n[local](local.md)\n[![CI][icon]][ci]\n",
  );
  await writeFile(
    path.join(directory, skill),
    "---\nname: wrong\ndescription:  \n---\n",
  );
  await writeFile(path.join(directory, "testdata/README.md"), "[x](typo.md)\n");
  const invalid = check();
  assert.equal(invalid.status, 1);
  assert.match(invalid.stderr, /testdata\/README.md:1: invalid local path/);
  assert.match(invalid.stderr, /new.md:1: unknown heading/);
  assert.match(invalid.stderr, /new.md:2: invalid local path/);
  assert.match(invalid.stderr, /new.md:3: invalid local path/);
  assert.match(invalid.stderr, /new.md:4: invalid local path/);
  assert.match(invalid.stderr, /new.md:5: undefined reference icon/);
  assert.match(invalid.stderr, /new.md:5: undefined reference ci/);
  assert.match(invalid.stderr, /skill name/);
  assert.match(invalid.stderr, /skill description/);
  await commit({
    [skill]: null,
    ".agents/skills/SKILL.md": "# Misplaced",
    ".agents/skills/demo/notes.md": "# More",
    ".agents/skills/folded/SKILL.md":
      "---\nname: folded\ndescription: 处理示例\n  输入\n---\n",
    ".agents/skills/blank/SKILL.md":
      "---\nname: blank\ndescription: '   '\n---\n# 处理示例输入\n",
  });
  const misplaced = check();
  assert.match(misplaced.stderr, /missing skill entry/);
  assert.match(misplaced.stderr, /expected .agents\/skills\/<name>\/SKILL.md/);
  assert.match(misplaced.stderr, /folded\/SKILL.md: expected a single-line/);
  assert.match(misplaced.stderr, /blank\/SKILL.md: expected a single-line/);
});
