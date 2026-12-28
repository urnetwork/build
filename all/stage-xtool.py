#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""stage-xtool.py <apple repo> <stage dir> ios|macos <frameworks dir>

Copies the Apple app into a stage directory and changes only the copy, so that xtool 2.0.0-beta.5 can take it on Linux.
The Xcode project and the sources in the repo are never written. Every change is printed: a build made from the stage is a
check of the code, never something to ship. xtool comes from XTOOL, or from PATH.
"""
import json, os, plistlib, re, shutil, struct, subprocess, sys, zlib

SPEC = re.compile(r"%(?:\d+\$)?(?:lld|llu|ld|lu|d|u|f|lf)")


def say(text):
    print("stage:", text)


def png(path):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    rows = b"".join(b"\0" + b"\x80\x80\x80\xff" * 8 for _ in range(8))
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 8, 8, 8, 6, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


def catalogs(app):
    for base, dirs, _ in os.walk(app):
        for d in dirs:
            if d.endswith(".xcassets"):
                yield os.path.join(base, d)


def images(app):
    heic = icons = 0
    for catalog in catalogs(app):
        for base, _, files in os.walk(catalog):
            path = os.path.join(base, "Contents.json")
            if not os.path.exists(path):
                continue
            with open(path) as f:
                contents = json.load(f)
            before = json.dumps(contents)
            if base.endswith(".appiconset"):
                named = [i for i in contents.get("images", []) if i.get("filename")]
                icons += len(contents.get("images", [])) - len(named)
                contents["images"] = named
            for image in contents.get("images", []):
                name = image.get("filename", "")
                if name.lower().endswith(".heic"):
                    os.remove(os.path.join(base, name))
                    image["filename"] = name[:-5] + ".png"
                    png(os.path.join(base, image["filename"]))
                    heic += 1
            if json.dumps(contents) != before:
                with open(path, "w") as f:
                    json.dump(contents, f)
    say(f"{heic} HEIC images replaced by grey placeholders (xtool's actool has no HEIC); {icons} icon entries without a file dropped")


def strings(app):
    changed = []
    for base, _, files in os.walk(app):
        for name in files:
            if not name.endswith(".xcstrings"):
                continue
            path = os.path.join(base, name)
            with open(path) as f:
                catalog = json.load(f)
            hit = False
            for key, entry in catalog["strings"].items():
                for loc in entry.get("localizations", {}).values():
                    plural = loc.get("variations", {}).get("plural")
                    if plural and any(len(SPEC.findall(v["stringUnit"]["value"])) > 1 for v in plural.values() if "stringUnit" in v):
                        loc.clear()
                        loc["stringUnit"] = plural["other"]["stringUnit"]
                        hit = True
                        if key not in changed:
                            changed.append(key)
            if hit:
                with open(path, "w") as f:
                    json.dump(catalog, f, ensure_ascii=False)
    say(f"{len(changed)} plural strings with two numbers flattened to their 'other' form (Apple's tool takes them, xtool's does not)")


def project(app):
    path = os.path.join(app, "app.xcodeproj/project.pbxproj")
    with open(path) as f:
        text = f.read()
    # a target that names its platforms but no SDK gets the builder's own: an Apple SDK on a Mac, Linux here
    fixed = []

    def sdk(m):
        if "SDKROOT" in m[0] or "SUPPORTED_PLATFORMS" not in m[0]:
            return m[0]
        fixed.append(1)
        return m[0].replace("SUPPORTED_PLATFORMS", "SDKROOT = auto;\n\t\t\t\tSUPPORTED_PLATFORMS", 1)

    text = re.sub(r"(?ms)^\t\t\tbuildSettings = \{.*?^\t\t\t\};", sdk, text)
    if fixed:
        say(f"SDKROOT = auto added to {len(fixed)} configurations that name no SDK")
    # macOS targets write .strings files as UTF-16 text; the copier on Linux can only write them the way iOS has them, binary
    text, n = re.subn(r"(?m)^(\t+)buildSettings = \{$", r'\g<0>\n\1\tSTRINGS_FILE_OUTPUT_ENCODING = binary;\n\1\tCODE_SIGNING_ALLOWED = NO;', text)
    say(f"in {n} configurations: .strings files written as binary (xtool cannot write text), and no signing, as in build.sh")
    kept = [l for l in text.split("\n") if "LaunchScreen.storyboard" not in l and "UILaunchStoryboardName" not in l]
    with open(path, "w") as f:
        f.write("\n".join(kept))
    say(f"LaunchScreen.storyboard taken out of the copied project (no ibtool on Linux), {text.count(chr(10)) + 1 - len(kept)} lines")
    metal = [os.path.join(b, n) for b, _, ns in os.walk(app) for n in ns if n.endswith(".metal")]
    for m in metal:
        os.remove(m)
        say(f"{os.path.relpath(m, app)} left out (needs Apple's Metal tools)")


def mac_assets(app):
    xtool = os.environ.get("XTOOL", "xtool")
    for catalog in list(catalogs(app)):
        folder = os.path.dirname(catalog)
        if "Preview" in catalog:
            shutil.rmtree(catalog)
            continue
        out = os.path.join(folder, "GeneratedAssetSymbols.swift")
        run = subprocess.run([xtool, "_emulate", "actool", "--compile", folder, "--platform", "macosx", "--minimum-deployment-target", "13.5",
                              "--generate-swift-asset-symbols", out, "--output-format", "human-readable-text", catalog], capture_output=True, text=True)
        if run.returncode or not os.path.exists(out):
            sys.exit(f"stage: asset symbols failed: {run.stdout}{run.stderr}")
        shutil.rmtree(catalog)
        say(f"{os.path.relpath(catalog, app)} left out for macOS (xtool compiles iOS catalogs only); its Swift symbols were generated")


def frameworks(source, dest):
    os.makedirs(dest, exist_ok=True)
    for name in ("URnetworkSdk", "URnetworkExtensionSdk"):
        src, dst = f"{source}/{name}.xcframework", f"{dest}/{name}.xcframework"
        if os.path.isdir(src):
            subprocess.run(["rsync", "-a", "--delete", f"{src}/", f"{dst}/"], check=True)
            say(f"{name}.xcframework from {source}")
            continue
        shutil.rmtree(dst, ignore_errors=True)
        # Swift files import the extension's framework by name, so give the project its headers; nothing can link against it
        base = f"{source}/URnetworkSdk.xcframework"
        with open(base + "/Info.plist", "rb") as f:
            info = plistlib.load(f)
        for lib in info["AvailableLibraries"]:
            arch = lib["LibraryIdentifier"]
            old, new = f"{base}/{arch}/URnetworkSdk.framework", f"{dst}/{arch}/{name}.framework"
            os.makedirs(new + "/Headers"), os.makedirs(new + "/Modules")
            for header in os.listdir(old + "/Headers"):
                with open(f"{old}/Headers/{header}") as f, open(f"{new}/Headers/{header.replace('URnetworkSdk', name)}", "w") as g:
                    g.write(f.read())
            with open(old + "/Modules/module.modulemap") as f, open(new + "/Modules/module.modulemap", "w") as g:
                g.write(f.read().replace("URnetworkSdk", name))
            with open(f"{new}/{name}", "wb") as f:
                f.write(b"!<arch>\n")
            for key in ("LibraryPath", "BinaryPath"):
                lib[key] = lib.get(key, "").replace("URnetworkSdk", name)
        with open(dst + "/Info.plist", "wb") as f:
            plistlib.dump(info, f)
        say(f"{name}.xcframework is NOT here: headers of the app's framework stand in, so the VPN extensions can compile but NOT link")


def main():
    if len(sys.argv) != 5 or sys.argv[3] not in ("ios", "macos"):
        sys.exit(__doc__)
    tree, stage, platform, source = sys.argv[1:5]
    # the changes are made beside the copy, which then takes only files whose content differs: an unchanged file keeps its
    # time, so the next build compiles just what was edited
    work, app = f"{stage}/next", f"{stage}/apple/app"
    os.makedirs(work, exist_ok=True), os.makedirs(app, exist_ok=True)
    subprocess.run(["rsync", "-a", "--delete", "--exclude", ".git", f"{tree}/app/", f"{work}/"], check=True)
    images(work), strings(work), project(work)
    if platform == "macos":
        mac_assets(work)
    subprocess.run(["rsync", "-rlpc", "--delete", "--exclude", "/xtool", f"{work}/", f"{app}/"], check=True)
    frameworks(source, f"{stage}/sdk/build/apple")


main()
