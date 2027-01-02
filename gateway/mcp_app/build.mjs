import { build } from "esbuild";
import { mkdir, readFile, readdir, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { Script } from "node:vm";

const root = dirname(fileURLToPath(import.meta.url));
const template = await readFile(resolve(root, "src/index.html"), "utf8");
const stylesheet = await readFile(resolve(root, "src/app.css"), "utf8");
const { outputFiles, metafile } = await build({
  entryPoints: [resolve(root, "src/app.js")],
  bundle: true,
  write: false,
  format: "iife",
  target: "es2022",
  minify: true,
  legalComments: "inline",
  metafile: true,
});
const bundle = outputFiles[0].text.replace(/<\/script/gi, "<\\/script");
if (!template.includes("<!-- APP_STYLES -->") || !template.includes("<!-- APP_SCRIPT -->")) {
  throw new Error("MCP App HTML template is missing a build placeholder");
}
const html = template
  .replace("<!-- APP_STYLES -->", () => stylesheet)
  .replace("<!-- APP_SCRIPT -->", () => `<script>${bundle}</script>`);
const inlineScript = html.match(/<script>([\s\S]*?)<\/script>/)?.[1];
if (!inlineScript) throw new Error("Generated MCP App HTML is missing its inline script");
new Script(inlineScript, { filename: "mcp-app-inline.js" });
const output = resolve(root, "dist/index.html");
await mkdir(dirname(output), { recursive: true });
await writeFile(output, html);

const packages = new Set();
for (const input of Object.keys(metafile.inputs)) {
  const packagePath = input.replaceAll("\\", "/").split("node_modules/").at(-1);
  if (!packagePath || packagePath === input) continue;
  const parts = packagePath.split("/");
  packages.add(parts[0].startsWith("@") ? parts.slice(0, 2).join("/") : parts[0]);
}

const notices = [];
for (const name of [...packages].sort()) {
  const packageDirectory = resolve(root, "node_modules", name);
  const metadata = JSON.parse(await readFile(resolve(packageDirectory, "package.json"), "utf8"));
  const files = (await readdir(packageDirectory))
    .filter(file => /^(LICENSE|LICENCE|COPYING|NOTICE|PATENTS)(\..*)?$/i.test(file))
    .sort();
  if (files.length === 0) throw new Error(`No license notice found for bundled package ${name}`);
  notices.push(`## ${metadata.name}@${metadata.version} (${metadata.license || "license unspecified"})\n\n` +
    (await Promise.all(files.map(file => readFile(resolve(packageDirectory, file), "utf8")))).join("\n\n"));
}
await writeFile(resolve(root, "dist/THIRD_PARTY_NOTICES.md"),
  `# MCP App bundled dependency notices\n\n${notices.join("\n\n---\n\n")}\n`);
