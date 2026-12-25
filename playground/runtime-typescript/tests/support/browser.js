import { once } from "node:events";
import http from "node:http";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { build } from "vite";
import { chromium } from "playwright";

const packageRoot = path.resolve(import.meta.dirname, "../..");

// Register cleanup before launch so cancellation also covers initialization.
export async function openBrowserPage(t, url, browserType = chromium) {
  let browser;
  t.onTestFinished(async () => {
    await browser?.close();
  });
  t.signal.addEventListener("abort", () => void browser?.close(), { once: true });
  browser = await browserType.launch({ headless: true, timeout: 300_000 });
  if (t.signal.aborted) {
    await browser.close();
    t.signal.throwIfAborted();
  }
  const page = await browser.newPage();
  page.setDefaultTimeout(300_000);
  await page.goto(url);
  return page;
}

// Keep the server test-owned, including failures during listen or browser launch.
export async function serveBrowserAssets(t, directory, prefix, routes = {}) {
  const server = http.createServer(async (request, response) => {
    try {
      const name = decodeURIComponent(new URL(request.url, "http://localhost").pathname);
      if (!name.startsWith(prefix)) throw new Error("unknown route");
      let source = routes[name];
      if (source === undefined) {
        const filename = path.resolve(directory, name.slice(prefix.length));
        if (!filename.startsWith(directory + path.sep)) throw new Error("invalid asset path");
        source = await readFile(filename);
      }
      response.setHeader(
        "Content-Type",
        name === prefix || name.endsWith(".html")
          ? "text/html"
          : name.endsWith(".js") || name.endsWith(".mjs")
            ? "text/javascript"
            : "application/octet-stream",
      );
      response.end(source instanceof URL ? await readFile(source) : source);
    } catch (error) {
      response.statusCode = 404;
      response.end(String(error));
    }
  });
  t.onTestFinished(async () => {
    server.closeAllConnections();
    if (server.listening) await new Promise((resolve) => server.close(resolve));
  });
  t.signal.throwIfAborted();
  t.signal.addEventListener("abort", () => server.closeAllConnections(), { once: true });
  server.listen({ host: "127.0.0.1", port: 0, signal: t.signal });
  await once(server, "listening", { signal: t.signal });
  return `http://127.0.0.1:${server.address().port}${prefix}`;
}

export async function createBrowserPage(t, routes = {}, browserType = chromium) {
  const assets = path.resolve(packageRoot, "dist");
  const url = await serveBrowserAssets(t, assets, "/", { "/": "<!doctype html>", ...routes });
  return openBrowserPage(t, url, browserType);
}

export async function readBrowserScenario(page) {
  await page.waitForFunction(() => "__miniGoResult" in globalThis || "__miniGoError" in globalThis);
  return page.evaluate(() => {
    if ("__miniGoError" in globalThis) throw new Error(globalThis.__miniGoError);
    return globalThis.__miniGoResult;
  });
}

export async function buildBrowserScenario(entry) {
  const output = await build({
    root: packageRoot,
    configFile: false,
    logLevel: "error",
    resolve: {
      alias: {
        "@d7z-team/mini-go/rpc": path.resolve(packageRoot, "dist/browser/rpc.js"),
        "@d7z-team/mini-go/tools": path.resolve(packageRoot, "dist/browser/tools.js"),
        "@d7z-team/mini-go": path.resolve(packageRoot, "dist/browser/index.js"),
      },
    },
    build: {
      write: false,
      target: "es2022",
      rolldownOptions: {
        input: entry.pathname,
        output: {
          format: "es",
          entryFileNames: "scenario.js",
          chunkFileNames: "chunks/[name]-[hash].js",
          assetFileNames: "assets/[name]-[hash][extname]",
        },
      },
    },
  });
  const routes = {};
  const bundles = Array.isArray(output) ? output : [output];
  for (const bundle of bundles) {
    for (const asset of bundle.output ?? bundle) {
      routes[`/${asset.fileName}`] = asset.type === "asset" ? asset.source : asset.code;
    }
  }
  return routes;
}
