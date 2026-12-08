// Add the new manifest to the cleanup list, keeping what earlier runs created
// (for example a rule in a monitoring namespace you have since changed).
import { existsSync, readFileSync } from "node:fs";
const [current, previous] = process.argv.slice(2);
const manifest = JSON.parse(readFileSync(current, "utf8"));
const key = (item) => [item.apiVersion, item.kind, item.metadata?.namespace, item.metadata?.name].join("/");
const seen = new Set(manifest.items.map(key));
if (existsSync(previous)) {
  for (const item of JSON.parse(readFileSync(previous, "utf8")).items) {
    if (item.metadata?.labels?.["app.kubernetes.io/part-of"] !== "oncall-change-example") {
      throw new Error("Refusing to replace an unrelated example cleanup manifest");
    }
    if (!seen.has(key(item))) { manifest.items.push(item); seen.add(key(item)); }
  }
}
process.stdout.write(JSON.stringify(manifest, null, 2) + "\n");
