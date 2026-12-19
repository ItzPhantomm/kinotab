#!/usr/bin/env node
"use strict";

const { spawnSync } = require("node:child_process");
const crypto = require("node:crypto");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const pkg = require("../package.json");
const REPO = process.env.KINOTAB_REPO || "ItzPhantomm/kinotab";

function platformKey() {
  let plat = process.platform;
  if (plat !== "linux" && plat !== "darwin" && plat !== "android") {
    throw new Error(`Unsupported platform: ${plat}`);
  }
  const arch = process.arch === "x64" ? "amd64" : process.arch === "arm64" ? "arm64" : null;
  if (!arch) {
    throw new Error(`Unsupported CPU architecture: ${process.arch}`);
  }
  return `${plat}-${arch}`;
}

async function fetchBuffer(url) {
  const res = await fetch(url);
  if (!res.ok) {
    throw new Error(`HTTP ${res.status} fetching ${url}`);
  }
  return Buffer.from(await res.arrayBuffer());
}

async function ensureBinary() {
  const key = platformKey();
  const cacheDir = path.join(os.homedir(), ".cache", "kinotab", "bin", pkg.version);
  const binPath = path.join(cacheDir, `kinotab-${key}`);
  if (fs.existsSync(binPath)) {
    return binPath;
  }
  const base = `https://github.com/${REPO}/releases/download/v${pkg.version}`;
  const asset = `kinotab-${key}`;
  const [binBuf, sumsBuf] = await Promise.all([
    fetchBuffer(`${base}/${asset}`),
    fetchBuffer(`${base}/SHA256SUMS.txt`),
  ]);
  const expectedLine = sumsBuf
    .toString("utf8")
    .split(/\r?\n/)
    .find((line) => line.endsWith(`  ${asset}`) || line.endsWith(` ${asset}`));
  if (!expectedLine) {
    throw new Error(`Checksum entry missing for ${asset}`);
  }
  const expected = expectedLine.trim().split(/\s+/)[0];
  const actual = crypto.createHash("sha256").update(binBuf).digest("hex");
  if (actual !== expected) {
    throw new Error(`SHA-256 mismatch for ${asset}`);
  }
  fs.mkdirSync(cacheDir, { recursive: true, mode: 0o700 });
  fs.writeFileSync(binPath, binBuf, { mode: 0o755 });
  return binPath;
}

ensureBinary()
  .then((bin) => {
    const res = spawnSync(bin, process.argv.slice(2), { stdio: "inherit" });
    process.exit(res.status ?? 1);
  })
  .catch((err) => {
    console.error(`kinotab wrapper error: ${err.message}`);
    process.exit(1);
  });
