import { requestJSON } from "./http.mjs";

const crateURL = "https://crates.io/api/v1/crates/mini-go";
const crateVersionsURL = `${crateURL}/versions`;
const npmURL = "https://registry.npmjs.org/@d7z-team%2fmini-go";

export async function publishedVersions(request = requestJSON) {
  const npm = await request(npmURL, { allowMissing: true });
  if (
    npm !== undefined &&
    (!npm?.versions ||
      typeof npm.versions !== "object" ||
      Array.isArray(npm.versions))
  ) {
    throw new Error("Invalid npm versions response");
  }
  const npmVersions = new Set(Object.keys(npm?.versions ?? {}));
  const crateVersions = new Set();
  const pages = new Set();
  let url = `${crateVersionsURL}?per_page=100`;
  while (url) {
    if (pages.has(url)) throw new Error("Repeated crates.io pagination cursor");
    pages.add(url);
    const data = await request(url, { allowMissing: pages.size === 1 });
    if (data === undefined && pages.size === 1) break;
    if (
      !Array.isArray(data?.versions) ||
      !data.meta ||
      typeof data.meta !== "object" ||
      !("next_page" in data.meta)
    ) {
      throw new Error("Invalid crates.io versions response");
    }
    for (const version of data.versions) {
      if (typeof version?.num !== "string" || !version.num)
        throw new Error("Invalid crate version");
      crateVersions.add(version.num);
    }
    if (data.meta.next_page === null) break;
    if (
      typeof data.meta.next_page !== "string" ||
      !data.meta.next_page.startsWith("?")
    ) {
      throw new Error("Invalid crates.io pagination cursor");
    }
    url = `${crateVersionsURL}${data.meta.next_page}`;
  }

  return { npmVersions, crateVersions };
}

// Only a 404 for this exact version permits an upload. A yanked crate still exists.
export async function hasCrate(
  { version, crateChecksum },
  request = requestJSON,
) {
  const data = await request(`${crateURL}/${version}`, { allowMissing: true });
  if (data === undefined) return false;
  if (data?.version?.num !== version || !data.version.checksum)
    throw new Error("Invalid crates.io version response");
  if (data.version.checksum !== crateChecksum)
    throw new Error(`crates.io checksum mismatch for ${version}`);
  return true;
}

export async function hasNpm({ version, npmIntegrity }, request = requestJSON) {
  const data = await request(`${npmURL}/${version}`, { allowMissing: true });
  if (data === undefined) return false;
  if (data?.version !== version || !data.dist?.integrity)
    throw new Error("Invalid npm version response");
  if (data.dist.integrity !== npmIntegrity)
    throw new Error(`npm integrity mismatch for ${version}`);
  return true;
}
