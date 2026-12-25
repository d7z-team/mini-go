import { test } from "vitest";
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { cp, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { chromium } from "playwright";
import { build, createServer, preview } from "vite";
import { serveBrowserAssets } from "./support/browser.js";
import { startPeer } from "./support/peer";

const exec = promisify(execFile);
const packageRoot = path.resolve(import.meta.dirname, "..");

test(
  "installed package runs in Node, browsers and Vite consumers",
  { timeout: 600_000 },
  async (t) => {
    const directory = await mkdtemp(path.join(tmpdir(), "mini-go-consumer-"));
    let browser;
    let dev;
    let production;
    // Register ownership before initialization; failure and cancellation clean up the same resources.
    const closeServers = async () => {
      await browser?.close();
      await dev?.close();
      await production?.close();
    };
    t.signal.addEventListener("abort", () => void closeServers(), { once: true });
    t.onTestFinished(async () => {
      await closeServers();
      await rm(directory, { recursive: true, force: true });
    });

    let tarball = process.env.MINIGO_PACKAGE_TARBALL;
    if (!tarball) {
      const packed = await exec(
        "npm",
        [
          "pack",
          "--ignore-scripts",
          "--json",
          "--cache",
          path.join(directory, ".npm-cache"),
          "--pack-destination",
          directory,
        ],
        { cwd: packageRoot, signal: t.signal },
      );
      tarball = path.join(directory, Object.values(JSON.parse(packed.stdout))[0].filename);
    }
    await cp(new URL("./fixtures/package/", import.meta.url), directory, { recursive: true });
    await writeFile(
      path.join(directory, "package.json"),
      JSON.stringify({ private: true, type: "module" }),
    );
    await exec(
      "npm",
      [
        "install",
        "--offline",
        "--no-audit",
        "--no-fund",
        "--cache",
        path.join(directory, ".npm-cache"),
        tarball,
      ],
      { cwd: directory, signal: t.signal },
    );
    await mkdir(path.join(directory, "public"));
    for (const name of ["image", "replacement", "symbols", "sources", "breakpoint"]) {
      await cp(
        path.resolve(packageRoot, "../../testdata/debug", name + ".json"),
        path.join(directory, "public", name + ".json"),
      );
    }
    const asm = path.resolve(packageRoot, "../../testdata/asm");
    for (const name of ["o0.json", "o2.json"]) {
      await cp(path.join(asm, name), path.join(directory, "public", name));
    }
    await cp(
      path.resolve(packageRoot, "../../testdata/rpc/generated/typescript"),
      path.join(directory, "generated"),
      { recursive: true },
    );
    await cp(path.join(asm, "generated/ops.ts"), path.join(directory, "generated/ops.ts"));
    const tsc = path.join(packageRoot, "node_modules/typescript/bin/tsc");
    for (const [resolution, files] of [
      ["NodeNext", ["types.ts", "worker.ts"]],
      ["Bundler", ["types.ts", "worker.ts", "bindings.ts", "main.ts"]],
    ]) {
      await exec(
        process.execPath,
        [
          tsc,
          ...(resolution === "NodeNext" ? ["--outDir", "compiled"] : ["--noEmit"]),
          "--strict",
          "--target",
          "ES2022",
          "--module",
          resolution === "Bundler" ? "ESNext" : "NodeNext",
          "--moduleResolution",
          resolution,
          ...files,
        ],
        { cwd: directory, signal: t.signal },
      );
    }

    // An installed consumer must release its runtime workers and exit.
    await exec(process.execPath, ["node.mjs"], {
      cwd: directory,
      timeout: 300_000,
      signal: t.signal,
    });

    const address = await startPeer(t);
    browser = await chromium.launch({ headless: true, timeout: 300_000 });
    t.signal.throwIfAborted();
    const visit = async (url) => {
      const page = await browser.newPage();
      page.setDefaultTimeout(300_000);
      const failures = [];
      page.on("pageerror", (error) => failures.push(error.message));
      try {
        await page.goto(url);
        await page.waitForFunction(
          () =>
            document.body.dataset.result !== undefined || document.body.dataset.error !== undefined,
        );
        const outcome = await page.evaluate(() => ({
          result: document.body.dataset.result,
          error: document.body.dataset.error,
        }));
        assert.deepEqual(failures, []);
        assert.equal(outcome.error, undefined);
        return JSON.parse(outcome.result);
      } finally {
        await page.close();
      }
    };

    // Direct browser consumption also resolves assets below a non-root path.
    const base = await serveBrowserAssets(t, directory, "/nested/");
    assert.equal(await visit(`${base}plain.html`), "42");

    dev = await createServer({
      configFile: false,
      root: directory,
      logLevel: "error",
      server: { host: "127.0.0.1", port: 0, proxy: { "/rpc": { target: address, ws: true } } },
    });
    await dev.listen();
    const expected = { before: "42", after: "43", generation: "2", rpc: "42" };
    assert.deepEqual(await visit(dev.resolvedUrls.local[0]), expected);
    await dev.close();
    dev = undefined;
    await build({
      configFile: false,
      root: directory,
      base: "./",
      logLevel: "error",
      build: { target: "es2022" },
    });
    production = await preview({
      configFile: false,
      root: directory,
      base: "/nested/",
      logLevel: "error",
      preview: { host: "127.0.0.1", port: 0, proxy: { "/rpc": { target: address, ws: true } } },
    });
    assert.deepEqual(await visit(production.resolvedUrls.local[0]), expected);
  },
);
