import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, realpathSync } from "node:fs";
import path from "node:path";
import { isDocumentation } from "./documentation.mjs";

const root = process.cwd();
const files = execFileSync(
  "git",
  ["ls-files", "-z", "--cached", "--others", "--exclude-standard"],
  { encoding: "utf8" },
)
  .split("\0")
  .filter((file) => file && existsSync(file));
const paths = new Set([root]);
const skills = new Set();
const headings = new Map();
const links = [];

function report(location, reason) {
  console.error(location + ": " + reason);
  process.exitCode = 1;
}

function referenceLabel(label) {
  return label.trim().replace(/\s+/g, " ").toLowerCase();
}

// Repository skills use a plain name and a single-line description.
function checkSkill(file, name, text) {
  const header = /^---\n([\s\S]*?)\n---(?:\n|$)/.exec(text)?.[1] ?? "";
  const fields = header.split(/\n(?=\S)/);
  const names = fields.filter((field) => field.startsWith("name:"));
  const descriptions = fields.filter((field) =>
    field.startsWith("description:"),
  );
  if (
    !/^[a-z0-9]+(-[a-z0-9]+)*$/.test(name) ||
    name.length > 64 ||
    names.length !== 1 ||
    /^name: +(\S+) *$/.exec(names[0])?.[1] !== name
  ) {
    report(file, "skill name must match its directory");
  }
  const description = /^description: +(.+)$/.exec(descriptions[0])?.[1].trim();
  if (
    descriptions.length !== 1 ||
    !description ||
    description.length > 1024 ||
    /^(?:"\s*"|'\s*'|[>|#])/.test(description)
  ) {
    report(file, "expected a single-line skill description");
  }
}

for (const file of files) {
  // Ignored build output and empty directories won't exist in a checkout.
  for (let dir = path.resolve(file); !paths.has(dir); dir = path.dirname(dir)) {
    paths.add(dir);
  }
  const skill = /^\.agents\/skills\/([^/]+)\//.exec(file)?.[1];
  if (skill) skills.add(skill);
  if (!/\.md$/i.test(file) || !isDocumentation(file)) continue;
  const text = readFileSync(file, "utf8").replaceAll("\r\n", "\n");
  if (file.startsWith(".agents/skills/") && file.endsWith("/SKILL.md")) {
    if (!skill || file !== `.agents/skills/${skill}/SKILL.md`) {
      report(file, "expected .agents/skills/<name>/SKILL.md");
    } else {
      checkSkill(file, skill, text);
    }
  }
  const anchors = new Set();
  const definitions = new Set();
  const references = new Map();
  headings.set(path.resolve(file), anchors);
  let fence;
  for (const [index, line] of text.split("\n").entries()) {
    if (fence) {
      if (fence.test(line)) fence = undefined;
      continue;
    }
    const marker = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1];
    if (marker) {
      fence = new RegExp(
        "^ {0,3}" + marker[0] + "{" + marker.length + ",}\\s*$",
      );
      continue;
    }
    if (/^(?: {4}|\t)/.test(line)) continue;
    const title = /^ {0,3}#{1,6}\s+(.+)/.exec(line)?.[1];
    if (title) {
      const slug = title
        .replace(/\s+#+\s*$/, "")
        .trim()
        .toLowerCase()
        .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
        .replace(/[^\p{L}\p{N}\p{M}_ -]/gu, "")
        .replaceAll(" ", "-");
      let id = slug;
      for (let i = 1; anchors.has(id); i++) id = slug + "-" + i;
      anchors.add(id);
    }
    const prose = line.replace(/(`+).*?\1/g, "");
    for (const match of prose.matchAll(/\]\[([^\[\]]+)\]/g)) {
      references.set(referenceLabel(match[1]), index + 1);
    }
    for (const [, label, enclosed, raw] of prose.matchAll(
      /(?:\]\(|^ {0,3}\[([^\]]+)\]:)\s*(?:<([^>]+)>|([^\s)]+))/g,
    )) {
      if (label) definitions.add(referenceLabel(label));
      const target = enclosed ?? raw;
      if (!/^(?:[a-z][\w+.-]*:|\/\/)/i.test(target)) {
        links.push({ file, line: index + 1, target });
      }
    }
  }
  for (const [label, line] of references) {
    if (!definitions.has(label)) {
      report(file + ":" + line, "undefined reference " + label);
    }
  }
}

for (const name of skills) {
  const file = ".agents/skills/" + name + "/SKILL.md";
  if (!headings.has(path.resolve(file))) report(file, "missing skill entry");
}
for (const { file, line, target } of links) {
  const location = file + ":" + line;
  const [url, fragment = ""] = target.split("#", 2);
  try {
    const dest = decodeURIComponent(url.split("?")[0]);
    const filePath = dest
      ? path.resolve(path.dirname(file), dest)
      : path.resolve(file);
    if (
      path.isAbsolute(dest) ||
      !paths.has(filePath) ||
      path.relative(root, realpathSync(filePath)).split(path.sep)[0] === ".."
    ) {
      report(location, "invalid local path " + target);
    } else if (
      fragment &&
      headings.has(filePath) &&
      !headings.get(filePath).has(decodeURIComponent(fragment))
    ) {
      report(location, "unknown heading " + target);
    }
  } catch (error) {
    report(location, target + " " + error.message);
  }
}
console.log(
  "Checked %d Markdown files, %d local links, %d skills",
  headings.size,
  links.length,
  skills.size,
);
