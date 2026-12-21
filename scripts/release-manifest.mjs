import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

function artifacts(directory, version) {
  if (!/^0\.0\.[1-9]\d*-git\.g[a-f0-9]{7}(?:\.dirty)?$/.test(version))
    throw new Error("Invalid release artifact version");
  const crate = `mini-go-${version}.crate`;
  const npm = `d7z-team-mini-go-${version}.tgz`;
  return {
    version,
    crates: [crate],
    crateChecksum: createHash("sha256")
      .update(readFileSync(path.join(directory, crate)))
      .digest("hex"),
    npm,
    npmIntegrity:
      "sha512-" +
      createHash("sha512")
        .update(readFileSync(path.join(directory, npm)))
        .digest("base64"),
  };
}

export function readRelease(directory) {
  const manifest = JSON.parse(
    readFileSync(path.join(directory, "release.json"), "utf8"),
  );
  const expected = artifacts(directory, manifest.version);
  if (
    !Array.isArray(manifest.crates) ||
    manifest.crates.length !== 1 ||
    manifest.crates[0] !== expected.crates[0] ||
    manifest.crateChecksum !== expected.crateChecksum ||
    manifest.npm !== expected.npm ||
    manifest.npmIntegrity !== expected.npmIntegrity
  ) {
    throw new Error("Release artifacts do not match the manifest");
  }
  return manifest;
}

if (import.meta.main) {
  const [directory, release, version] = process.argv.slice(2);
  if (release) {
    const manifest = {
      ...JSON.parse(release),
      ...artifacts(directory, version),
    };
    writeFileSync(
      path.join(directory, "release.json"),
      JSON.stringify(manifest, null, 2) + "\n",
    );
  } else {
    console.log(readRelease(directory).version);
  }
}
