export async function requestJSON(
  url,
  { allowMissing = false, headers = {} } = {},
) {
  const response = await fetch(url, {
    headers: {
      "User-Agent": "mini-go-ci (https://github.com/d7z-team/mini-go)",
      ...headers,
    },
    signal: AbortSignal.timeout(30_000),
  });
  if (response.status === 404 && allowMissing) return undefined;
  if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`);
  return response.json();
}
