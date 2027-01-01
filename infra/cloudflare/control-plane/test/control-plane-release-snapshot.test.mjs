import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  access,
  chmod,
  mkdir,
  mkdtemp,
  readFile,
  realpath,
  rm,
  stat,
  symlink,
  unlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  createControlPlaneReleaseSnapshot,
  MAX_SOURCE_BYTES,
  MAX_SOURCE_FILES,
  parseTaggedTree,
  safeGitEnvironment,
} from "../scripts/control-plane-release-snapshot.mjs";
import { runProductionWranglerDeploy } from
  "../scripts/deploy-release.mjs";
import { privateDeploymentConfigMain } from
  "../scripts/verify-deployment.mjs";
import { sourceIdentity } from "../scripts/source-identity.mjs";
import { PRODUCTION_CLOUDFLARE_ACCOUNT_ID } from
  "../../agent-email/scripts/wrangler-environment.mjs";

const REVIEWED_ENV =
  "# Intentionally empty: production Wrangler commands must not load local dotenv files.\n";

function taggedTreeInventory(fileCount) {
  const paths = [
    ".dockerignore",
    "images/witself-control-plane/Dockerfile",
    "infra/cloudflare/control-plane/src/index.js",
  ];
  while (paths.length < fileCount) {
    paths.push(`source/file-${paths.length}.txt`);
  }
  return Buffer.from(paths.map((path) =>
    `100644 blob ${"a".repeat(40)} 1\t${path}\0`).join(""));
}

test("tagged control-plane inventory accepts 2,100 files above the old cap", () => {
  const inventory = parseTaggedTree(taggedTreeInventory(2100));
  assert.equal(inventory.entries.length, 2100);
  assert.equal(inventory.byteCount, 2100);
});

test("tagged control-plane inventory accepts exactly 8,192 files", () => {
  const inventory = parseTaggedTree(taggedTreeInventory(8192));
  assert.equal(inventory.entries.length, 8192);
});

test("tagged control-plane inventory refuses 8,193 files", () => {
  assert.throws(() => parseTaggedTree(taggedTreeInventory(8193)), {
    message: "tagged control-plane repository inventory was outside its file limit",
  });
});

// The tracked files as the Git index holds them: mode, object, bytes and path. Returns nothing
// after skipping the test where there is no Git work tree for this repository.
async function trackedInventory(t) {
  const repositoryRoot = await realpath(fileURLToPath(
    new URL("../../../../", import.meta.url),
  ));
  const run = (args, input) => spawnSync("git", args, {
    cwd: repositoryRoot,
    env: safeGitEnvironment(),
    encoding: "utf8",
    stdio: ["pipe", "pipe", "pipe"],
    input,
    maxBuffer: 16 * 1024 * 1024,
    timeout: 60_000,
  });
  const workTree = run(["rev-parse", "--show-toplevel"]);
  if (workTree.error?.code === "ENOENT" ||
      (workTree.status !== 0 && /not a git repository/i.test(workTree.stderr))) {
    t.skip("snapshot headroom requires a Git work tree; Git or repository metadata is unavailable (for example, a tarball checkout)");
    return undefined;
  }
  assert.equal(workTree.status, 0, "could not locate the snapshot Git work tree");
  if (await realpath(workTree.stdout.trim()) !== repositoryRoot) {
    t.skip("snapshot headroom requires this repository's Git work tree; only an enclosing work tree was found");
    return undefined;
  }
  const output = (args, input) => {
    const result = run(args, input);
    assert.equal(result.status, 0, `could not read snapshot headroom with git ${args[0]}`);
    return result.stdout;
  };
  const files = output(["ls-files", "-z"]).split("\0").filter(Boolean);
  const stagedFiles = output(["ls-files", "-z", "-s"]).split("\0").filter(Boolean);
  assert.equal(stagedFiles.length, files.length, "tracked snapshot inventory count changed");
  const staged = stagedFiles.map((record) => {
    const match = /^(\d{6}) ([0-9a-f]{40}|[0-9a-f]{64}) 0\t([\s\S]+)$/.exec(record);
    assert.ok(match, "snapshot headroom requires a resolved Git index");
    return { mode: match[1], oid: match[2], path: match[3] };
  });
  const sizes = output(
    ["cat-file", "--batch-check=%(objecttype) %(objectsize)"],
    `${staged.map((entry) => entry.oid).join("\n")}\n`,
  ).trim().split("\n");
  assert.equal(sizes.length, files.length, "tracked snapshot blob count changed");
  return staged.map((entry, index) => {
    const match = /^blob ([0-9]+)$/.exec(sizes[index]);
    assert.ok(match, "snapshot headroom requires tracked Git blobs");
    const bytes = Number(match[1]);
    assert.ok(Number.isSafeInteger(bytes), "tracked snapshot blob size was invalid");
    return { ...entry, bytes };
  });
}

test("tracked repository stays within 75 percent of the snapshot caps", async (t) => {
  const tracked = await trackedInventory(t);
  if (!tracked) return;
  const byteCount = tracked.reduce((total, entry) => total + entry.bytes, 0);
  const guidance = "raise the snapshot cap in control-plane-release-snapshot.mjs in a reviewed change before the next release";
  t.diagnostic(`tracked snapshot inventory: ${tracked.length} files, ${byteCount} bytes`);
  assert.ok(tracked.length <= MAX_SOURCE_FILES * 0.75,
    `tracked file count ${tracked.length} exceeds 75 percent of file cap ${MAX_SOURCE_FILES}; ${guidance}`);
  assert.ok(byteCount <= MAX_SOURCE_BYTES * 0.75,
    `tracked bytes ${byteCount} exceeds 75 percent of byte cap ${MAX_SOURCE_BYTES}; ${guidance}`);
});

// A release reads every tracked file through parseTaggedTree, which refuses a name, a kind or a
// size outside its rules. Without this row such a file passes every other check and then stops
// the next release: one name with a space in it is enough.
test("tracked repository satisfies the tagged snapshot inventory rules", async (t) => {
  const tracked = await trackedInventory(t);
  if (!tracked) return;
  const record = (entry) => `${entry.mode} blob ${entry.oid} ${entry.bytes}\t${entry.path}\0`;
  const accepted = (entries) => {
    try {
      return parseTaggedTree(Buffer.from(entries.map(record).join(""))).entries.length === entries.length;
    } catch {
      return false;
    }
  };
  if (accepted(tracked)) return;
  // Name the files. Each is read beside the three files an inventory must hold.
  const required = [
    ".dockerignore",
    "images/witself-control-plane/Dockerfile",
    "infra/cloudflare/control-plane/src/index.js",
  ].map((path) => tracked.find((entry) => entry.path === path));
  assert.ok(required.every(Boolean) && accepted(required),
    "the tracked repository lacks a file the release snapshot requires, or one of them is outside its rules");
  const refused = tracked.filter((entry) => !required.includes(entry) && !accepted([...required, entry]))
    .map((entry) => JSON.stringify(entry.path));
  assert.equal(refused.length, 0,
    `${refused.length} tracked files are outside the release snapshot's rules for a name (letters, digits and _@+.- only, 16 levels, 512 bytes), a kind or a size (16 MiB): ${refused.slice(0, 10).join(", ")}`);
  assert.fail("the tracked repository as a whole is outside the release snapshot's limits");
});

// Windows reserves these names for devices, whatever follows the first period: aux.md is one of
// them, and so is a folder named Con. It cannot store a name that ends in a period or a space
// either, and its classic limit for a whole path is 260 characters with the checkout folder in
// front. To Windows and to macOS two names that differ only in the case of their letters are one
// file, a folder and a file included. The inventory rules above already refuse every other
// character Windows cannot store. Returns one sentence per refusal.
const WINDOWS_DEVICE_NAME = /^(con|prn|aux|nul|com[0-9]|lpt[0-9]) *([.:]|$)/i;
const MAX_CHECKOUT_PATH_BYTES = 200;
function checkoutRefusals(paths) {
  const refusals = [];
  const spellings = new Map();
  for (const path of paths) {
    const parts = path.split("/");
    if (parts.some((part) => WINDOWS_DEVICE_NAME.test(part))) {
      refusals.push(`${JSON.stringify(path)} has a name Windows reserves for a device`);
    }
    if (parts.some((part) => /[. ]$/.test(part))) {
      refusals.push(`${JSON.stringify(path)} has a name that ends in a period or a space`);
    }
    if (Buffer.byteLength(path) > MAX_CHECKOUT_PATH_BYTES) {
      refusals.push(`${JSON.stringify(path)} is longer than ${MAX_CHECKOUT_PATH_BYTES} bytes`);
    }
    parts.forEach((_, index) => {
      const name = parts.slice(0, index + 1).join("/");
      const known = spellings.get(name.toLowerCase());
      if (known === undefined) {
        spellings.set(name.toLowerCase(), name);
      } else if (known !== name) {
        const refusal = `${JSON.stringify(known)} and ${JSON.stringify(name)} differ only in the case of their letters`;
        if (!refusals.includes(refusal)) refusals.push(refusal);
      }
    });
  }
  return refusals;
}

test("checkout rules accept ordinary names and refuse what Windows or macOS cannot hold", () => {
  assert.deepEqual(checkoutRefusals([
    ".gitignore", "README.md", "docs/auxiliary.md", "docs/console.md", "docs/com.md", "docs/com10.md",
    "docs/lpt.md", "docs/nulls.md", "docs/a.aux", "docs/aux1.md", "docs/con-fig.md", "docs/a..b",
    "docs/.nul", "src/Shell/App.swift", "src/Shell/AppTab.swift",
    `${"d".repeat(96)}/${"f".repeat(103)}`,
  ]), []);
  const device = (path) => [`${JSON.stringify(path)} has a name Windows reserves for a device`];
  for (const path of ["aux", "docs/aux.md", "docs/AUX.md", "docs/Aux.tar.gz", "Con/x.md", "docs/prn", "docs/NUL.txt",
    "docs/com1.md", "docs/COM9", "docs/com0.md", "docs/lpt1.md", "docs/LPT9.md", "docs/lpt0", "a/b/nul/c.md",
    "docs/aux:stream"]) {
    assert.deepEqual(checkoutRefusals([path]), device(path), path);
  }
  assert.deepEqual(checkoutRefusals(["docs/aux .md"]), device("docs/aux .md"));
  for (const path of ["docs/Now./Screen.swift", "docs/file.", "docs/file ", "trailing./x"]) {
    assert.deepEqual(checkoutRefusals([path]), [`${JSON.stringify(path)} has a name that ends in a period or a space`], path);
  }
  const long = `${"d".repeat(96)}/${"f".repeat(104)}`;
  assert.deepEqual(checkoutRefusals([long]), [`${JSON.stringify(long)} is longer than 200 bytes`]);
  // Files, a file and a folder, and two folders: each pair once, however many files lie below.
  assert.deepEqual(checkoutRefusals(["docs/Readme.md", "docs/README.md"]),
    ['"docs/Readme.md" and "docs/README.md" differ only in the case of their letters']);
  assert.deepEqual(checkoutRefusals(["src/Now", "src/now/Screen.swift"]),
    ['"src/Now" and "src/now" differ only in the case of their letters']);
  assert.deepEqual(checkoutRefusals(["Apps/a.md", "Apps/b.md", "apps/c.md", "apps/d.md"]),
    ['"Apps" and "apps" differ only in the case of their letters']);
  assert.deepEqual(checkoutRefusals(["docs/a.md", "docs/a.md"]), []);
  assert.deepEqual(checkoutRefusals(["docs/aux.md", "docs/AUX.md"]), [
    ...device("docs/aux.md"), ...device("docs/AUX.md"),
    '"docs/aux.md" and "docs/AUX.md" differ only in the case of their letters',
  ]);
});

// The product's Windows and macOS jobs do not run for a change of research documents or of the
// iPhone and iPad app alone. Without this row a name those machines cannot check out passes such
// a change and then stops the checkout of every later one.
test("tracked repository can be checked out on Windows and macOS", async (t) => {
  const tracked = await trackedInventory(t);
  if (!tracked) return;
  const refusals = checkoutRefusals(tracked.map((entry) => entry.path));
  assert.equal(refusals.length, 0,
    `${refusals.length} tracked names cannot be checked out on Windows or macOS: ${refusals.slice(0, 10).join("; ")}`);
});

function git(repositoryRoot, args, environment = {}) {
  const result = spawnSync("git", args, {
    cwd: repositoryRoot,
    env: { ...process.env, ...environment },
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
  });
  assert.equal(result.status, 0, result.stderr);
  return result.stdout.trim();
}

async function write(path, value, mode = 0o644) {
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, value, { mode });
}

async function createFixture() {
  const directory = await mkdtemp(join(tmpdir(), "witself-cp-release-fixture-"));
  const repositoryRoot = join(directory, "checkout");
  await mkdir(repositoryRoot);
  const packageDefinition = {
    name: "witself-control-plane-deploy",
    private: true,
    dependencies: { "@cloudflare/containers": "^0.0.28" },
  };
  const lockDefinition = {
    name: "witself-control-plane-deploy",
    lockfileVersion: 3,
    requires: true,
    packages: {
      "": packageDefinition,
      "node_modules/@cloudflare/containers": {
        version: "0.0.28",
        resolved:
          "https://registry.npmjs.org/@cloudflare/containers/-/containers-0.0.28.tgz",
        integrity: "sha512-QUFBQQ==",
      },
    },
  };
  await Promise.all([
    write(join(repositoryRoot, ".dockerignore"), [
      ".git",
      "node_modules",
      "infra/cloudflare/control-plane/node_modules",
      "infra/cloudflare/witself-control-plane-deploy-*/",
      "",
    ].join("\n")),
    write(join(repositoryRoot, ".gitignore"), [
      ".env",
      "infra/cloudflare/control-plane/node_modules/",
      "",
    ].join("\n")),
    write(
      join(repositoryRoot, "images/witself-control-plane/Dockerfile"),
      "FROM scratch\nCOPY . .\n",
    ),
    write(
      join(repositoryRoot, "infra/cloudflare/wrangler-production-empty.env"),
      REVIEWED_ENV,
    ),
    write(
      join(repositoryRoot, "infra/cloudflare/control-plane/src/index.js"),
      "export default { fetch() { return new Response('tagged'); } };\n",
    ),
    write(
      join(repositoryRoot, "infra/cloudflare/control-plane/package.json"),
      `${JSON.stringify(packageDefinition, null, 2)}\n`,
    ),
    write(
      join(repositoryRoot, "infra/cloudflare/control-plane/package-lock.json"),
      `${JSON.stringify(lockDefinition, null, 2)}\n`,
    ),
  ]);
  git(repositoryRoot, ["init", "-q"]);
  git(repositoryRoot, ["config", "user.email", "release-test@witwave.ai"]);
  git(repositoryRoot, ["config", "user.name", "Release Test"]);
  git(repositoryRoot, ["add", "."]);
  git(repositoryRoot, ["commit", "-qm", "release fixture"], {
    GIT_AUTHOR_DATE: "2026-08-14T12:00:00Z",
    GIT_COMMITTER_DATE: "2026-08-14T12:00:00Z",
  });
  git(repositoryRoot, ["tag", "v1.2.3"]);

  const installedDependencyRoot = join(
    repositoryRoot,
    "infra/cloudflare/control-plane/node_modules/@cloudflare/containers",
  );
  await Promise.all([
    write(join(installedDependencyRoot, "package.json"), `${JSON.stringify({
      name: "@cloudflare/containers",
      version: "0.0.28",
      exports: { ".": { import: "./dist/index.js" } },
      files: ["dist"],
    }, null, 2)}\n`),
    write(
      join(installedDependencyRoot, "dist/index.js"),
      "export class Container {}\nexport const getContainer = () => null;\n",
    ),
  ]);
  return {
    directory,
    repositoryRoot,
    installedDependencyRoot,
    identity: sourceIdentity({ repositoryRoot }),
  };
}

function renderedConfig() {
  return `${JSON.stringify({
    name: "witself-control-plane",
    main: "src/index.js",
    containers: [{
      image: "../../../images/witself-control-plane/Dockerfile",
      image_build_context: "../../..",
    }],
  }, null, 2)}\n`;
}

test("tagged control-plane snapshot freezes Worker, dependency, and Docker context", async () => {
  const fixture = await createFixture();
  let snapshot;
  try {
    snapshot = await createControlPlaneReleaseSnapshot({
      identity: fixture.identity,
      repositoryRoot: fixture.repositoryRoot,
      installedDependencyRoot: fixture.installedDependencyRoot,
      render: (path) => write(path, renderedConfig(), 0o600),
    });
    assert.match(snapshot.inventory.sha256, /^[0-9a-f]{64}$/);
    assert.ok(snapshot.inventory.file_count >= 9);
    assert.ok(snapshot.inventory.byte_count > 0);
    assert.equal(
      relative(fixture.repositoryRoot, snapshot.repositoryRoot).startsWith(".."),
      true,
    );
    assert.equal((await stat(snapshot.repositoryRoot)).mode & 0o777, 0o555);
    assert.equal((await stat(snapshot.entrypointTarget)).mode & 0o777, 0o444);
    assert.equal(
      await readFile(snapshot.entrypointTarget, "utf8"),
      "export default { fetch() { return new Response('tagged'); } };\n",
    );

    const config = JSON.parse(await snapshot.readText());
    const configDirectory = dirname(snapshot.path);
    assert.equal(config.main, "../control-plane/src/index.js");
    assert.equal(resolve(configDirectory, config.main), snapshot.entrypointTarget);
    assert.equal(
      resolve(configDirectory, config.containers[0].image),
      join(snapshot.repositoryRoot, "images/witself-control-plane/Dockerfile"),
    );
    assert.equal(
      resolve(configDirectory, config.containers[0].image_build_context),
      snapshot.repositoryRoot,
    );
    assert.equal(
      privateDeploymentConfigMain(snapshot.path, snapshot.controlPlaneRoot),
      "../control-plane/src/index.js",
    );
    assert.equal(
      await readFile(join(
        snapshot.controlPlaneRoot,
        "node_modules/@cloudflare/containers/dist/index.js",
      ), "utf8"),
      "export class Container {}\nexport const getContainer = () => null;\n",
    );

    await Promise.all([
      writeFile(
        join(fixture.repositoryRoot, "infra/cloudflare/control-plane/src/index.js"),
        "throw new Error('live checkout poison');\n",
      ),
      writeFile(
        join(fixture.repositoryRoot, "images/witself-control-plane/Dockerfile"),
        "FROM attacker.invalid/image\n",
      ),
      writeFile(
        join(fixture.installedDependencyRoot, "dist/index.js"),
        "throw new Error('live dependency poison');\n",
      ),
      writeFile(join(fixture.repositoryRoot, ".env"), "SECRET=poison\n"),
    ]);
    await snapshot.assertUnchanged();
    await assert.rejects(
      access(join(snapshot.repositoryRoot, ".env")),
      { code: "ENOENT" },
    );
    let wranglerCalls = 0;
    await runProductionWranglerDeploy(
      ["deploy", "--config", snapshot.path, "--strict"],
      {
        environment: {
          PATH: process.env.PATH,
          CLOUDFLARE_ACCOUNT_ID: PRODUCTION_CLOUDFLARE_ACCOUNT_ID,
          CLOUDFLARE_API_TOKEN: "canonical-production-token",
        },
        cwd: snapshot.workDirectory,
        reviewedEnvironmentFile: snapshot.reviewedEnvironmentFile,
        runCommand: async (command, args, options) => {
          wranglerCalls += 1;
          assert.equal(command, "wrangler");
          assert.equal(options.cwd, snapshot.workDirectory);
          assert.deepEqual(args.slice(-2), [
            "--env-file", snapshot.reviewedEnvironmentFile,
          ]);
          const configPath = args[args.indexOf("--config") + 1];
          assert.equal(configPath, snapshot.path);
          const frozenConfig = JSON.parse(await readFile(configPath, "utf8"));
          assert.equal(
            await readFile(resolve(dirname(configPath), frozenConfig.main), "utf8"),
            "export default { fetch() { return new Response('tagged'); } };\n",
          );
          assert.equal(
            resolve(
              dirname(configPath),
              frozenConfig.containers[0].image_build_context,
            ),
            snapshot.repositoryRoot,
          );
        },
      },
    );
    assert.equal(wranglerCalls, 1);

    const extraConfigFile = join(dirname(snapshot.path), ".env");
    await writeFile(extraConfigFile, "CLOUDFLARE_ACCOUNT_ID=attacker\n");
    await assert.rejects(
      snapshot.assertUnchanged(),
      /private deployment configuration had unsafe metadata/,
    );
    await unlink(extraConfigFile);
    await snapshot.assertUnchanged();

    await chmod(snapshot.entrypointTarget, 0o600);
    await writeFile(snapshot.entrypointTarget, "changed snapshot\n");
    await assert.rejects(
      snapshot.assertUnchanged(),
      /release snapshot changed during deployment/,
    );
  } finally {
    const snapshotRoot = snapshot?.directory;
    await snapshot?.cleanup();
    if (snapshotRoot) {
      await assert.rejects(access(snapshotRoot), { code: "ENOENT" });
    }
    await rm(fixture.directory, { recursive: true, force: true });
  }
});

test("unsafe repository export fails closed and removes its external snapshot", async () => {
  const fixture = await createFixture();
  let snapshotRoot = "";
  try {
    await assert.rejects(
      createControlPlaneReleaseSnapshot({
        identity: fixture.identity,
        repositoryRoot: fixture.repositoryRoot,
        installedDependencyRoot: fixture.installedDependencyRoot,
        exportRepository: async (_source, destination) => {
          snapshotRoot = dirname(destination);
          await Promise.all([
            write(join(destination, ".dockerignore"), [
              "node_modules",
              "infra/cloudflare/control-plane/node_modules",
              "infra/cloudflare/witself-control-plane-deploy-*/",
              "",
            ].join("\n")),
            write(
              join(destination, "images/witself-control-plane/Dockerfile"),
              "FROM scratch\n",
            ),
            write(
              join(destination, "infra/cloudflare/wrangler-production-empty.env"),
              REVIEWED_ENV,
            ),
            write(
              join(destination, "infra/cloudflare/control-plane/src/index.js"),
              "export default {};\n",
            ),
            write(
              join(destination, "infra/cloudflare/control-plane/package.json"),
              await readFile(join(
                fixture.repositoryRoot,
                "infra/cloudflare/control-plane/package.json",
              )),
            ),
            write(
              join(destination, "infra/cloudflare/control-plane/package-lock.json"),
              await readFile(join(
                fixture.repositoryRoot,
                "infra/cloudflare/control-plane/package-lock.json",
              )),
            ),
          ]);
          await symlink(
            "index.js",
            join(destination, "infra/cloudflare/control-plane/src/escape.mjs"),
          );
        },
        render: (path) => write(path, renderedConfig(), 0o600),
      }),
      /non-file entry/,
    );
    assert.notEqual(snapshotRoot, "");
    await assert.rejects(access(snapshotRoot), { code: "ENOENT" });
  } finally {
    await rm(fixture.directory, { recursive: true, force: true });
  }
});

test("failed snapshot config rendering removes the complete external build context", async () => {
  const fixture = await createFixture();
  let snapshotRoot = "";
  try {
    await assert.rejects(
      createControlPlaneReleaseSnapshot({
        identity: fixture.identity,
        repositoryRoot: fixture.repositoryRoot,
        installedDependencyRoot: fixture.installedDependencyRoot,
        render: async (_path, layout) => {
          snapshotRoot = layout.directory;
          throw new Error("simulated snapshot render failure");
        },
      }),
      /simulated snapshot render failure/,
    );
    assert.notEqual(snapshotRoot, "");
    await assert.rejects(access(snapshotRoot), { code: "ENOENT" });
  } finally {
    await rm(fixture.directory, { recursive: true, force: true });
  }
});
