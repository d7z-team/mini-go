import path from "node:path";

export function isDocumentation(name) {
  if (!/\.(md|mdx|rst)$/i.test(name)) return false;
  // Markdown fixtures are inputs; only their README guides are documentation.
  if (/(^|\/)(testdata|fixtures|assets)\//.test(name)) {
    return /^readme(?:[_-][\w-]+)?\.(md|mdx|rst)$/i.test(
      path.posix.basename(name),
    );
  }
  return true;
}
