import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { test } from "node:test";

import { localizationInventory } from "./release-app-localization-corpus.mjs";

test("the inventory binds every generated output, including localized release notes", () => {
    const outputs = {
        "linux/app/po/zz.po": 'msgid "Example"\nmsgstr "Sample"\n',
        "android/app/app/src/main/res/values/strings.xml": "<resources/>\n",
        "apple/app/network/Shared/Resources/Localizable.xcstrings": "{}\n",
        "linux/app/po/LINGUAS": "zz\n",
        "android/app/app/src/main/assets/release_notes.json": '{"note":"Example"}\n',
        "apple/app/network/Shared/Resources/zz.lproj/AppShortcuts.strings": '"Example" = "Sample";\n',
        "windows/app/src/App/Strings/zz/Resources.resw": "<root/>\n",
    };
    const inventory = localizationInventory(outputs);
    assert.equal(inventory.schema, 1);
    assert.deepEqual(inventory.files.map(entry => entry.path), Object.keys(outputs).sort());
    assert.deepEqual(inventory.files.map(entry => entry.format), [
        "json", "android-xml", "json", "apple-strings", "text", "gettext", "xml",
    ]);
    for (const entry of inventory.files) {
        assert.equal(entry.sha256, createHash("sha256").update(outputs[entry.path]).digest("hex"));
        assert.deepEqual(Object.keys(entry).sort(), ["format", "path", "sha256"]);
    }
});

test("missing output and an unsupported output format each fail", () => {
    assert.throws(() => localizationInventory({}));
    assert.throws(() => localizationInventory({"app/output.opaque": "Example"}));
});
