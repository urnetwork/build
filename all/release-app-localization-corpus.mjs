// Inventory the exact outputs of the shared native-app localization generator.
// The Python adapter invokes this module inside its bounded private worker.

import { createHash } from "node:crypto";
import { basename, extname, join } from "node:path";
import { pathToFileURL } from "node:url";

const formats = new Map([
    [".json", "json"],
    [".xcstrings", "json"],
    [".xml", "xml"],
    [".resw", "xml"],
    [".strings", "apple-strings"],
    [".po", "gettext"],
    [".pot", "gettext"],
    [".txt", "text"],
]);

const androidResources = /^android\/app\/app\/src\/main\/res\/values(?:-[^/]+)?\/strings\.xml$/;

export function localizationInventory(outputs) {
    const files = [];
    for (const path of Object.keys(outputs).sort()) {
        let format = formats.get(extname(path));
        if (androidResources.test(path)) {
            format = "android-xml";
        } else if (basename(path) === "LINGUAS") {
            format = "text";
        }
        if (format === undefined || typeof outputs[path] !== "string") {
            throw new Error("Invalid native-app localization output.");
        }
        const sha256 = createHash("sha256").update(outputs[path], "utf8").digest("hex");
        files.push({path, format, sha256});
    }
    if (files.length === 0) {
        throw new Error("Invalid native-app localization output.");
    }
    return {schema: 1, files};
}

export async function nativeLocalizationInventory(root) {
    process.env.URNETWORK_ROOT = root;
    const source = pathToFileURL(join(root, "localizations/gen/generate.mjs"));
    const {build} = await import(source);
    return localizationInventory(build());
}
