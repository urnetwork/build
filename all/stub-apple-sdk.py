#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""stub-apple-sdk.py <headers dir> <framework name> <out dir>

Makes <out dir>/<name>.xcframework for a compile check of the Apple app on Linux: the headers gobind writes for the sdk, over a
binary in which every function stops the program. The app compiles and links against it and can never run with it.
DEVELOPER_DIR is the Contents/Developer folder of an installed Xcode; clang comes from CLANG, or from PATH.
"""
import os, plistlib, re, shutil, subprocess, sys

CLANG = shutil.which(os.environ.get("CLANG", "clang")) or sys.exit("stub-apple-sdk: no clang")
PLATFORMS = os.environ.get("DEVELOPER_DIR", "") + "/Platforms"
SLICES = {
    "ios-arm64": (["arm64"], "ios", "iPhoneOS", "arm64-apple-ios16.0"),
    "macos-arm64": (["arm64"], "macos", "MacOSX", "arm64-apple-macos13.5"),
}


def stubs(headers):
    out = ["#pragma clang diagnostic ignored \"-Weverything\"", "@import Foundation;"]
    out += [f'#import "{h}"' for h in sorted(os.listdir(headers)) if h.endswith(".h")]
    seen = set()
    for h in sorted(os.listdir(headers)):
        text = open(os.path.join(headers, h)).read()
        text = re.sub(r"/\*.*?\*/", "", text, flags=re.S)
        text = re.sub(r"(?m)//.*$", "", text)
        for name in re.findall(r"(?m)^@interface (\w+) :", text):
            if name not in seen:
                seen.add(name)
                out.append(f"@implementation {name}\n@end")
        for decl in re.findall(r"(?ms)^FOUNDATION_EXPORT\s+(.*?);", text):
            decl = " ".join(decl.split())
            if decl in seen:
                continue
            seen.add(decl)
            out.append(f"{decl} {{ __builtin_trap(); }}" if decl.endswith(")") else f"{decl} = 0;")
    return "\n".join(out) + "\n"


def main():
    if len(sys.argv) != 4 or not os.path.isdir(PLATFORMS):
        sys.exit(__doc__)
    headers, name, out = sys.argv[1:4]
    root = f"{out}/{name}.xcframework"
    shutil.rmtree(root, ignore_errors=True)
    libraries = []
    for slice_, (archs, platform, sdk, target) in SLICES.items():
        top = f"{root}/{slice_}/{name}.framework"
        # a Mac framework keeps its files in a version folder, with links beside it
        fw = f"{top}/Versions/A" if platform == "macos" else top
        info = f"{fw}/Resources" if platform == "macos" else fw
        for d in (f"{fw}/Headers", f"{fw}/Modules", info):
            os.makedirs(d, exist_ok=True)
        names = [h for h in sorted(os.listdir(headers)) if h.endswith(".objc.h") or h == "ref.h"]
        for h in names:
            shutil.copy(f"{headers}/{h}", f"{fw}/Headers/{h}")
        with open(f"{fw}/Headers/{name}.h", "w") as f:
            f.write("".join(f'#include "{h}"\n' for h in names if h != "ref.h"))
        with open(f"{fw}/Modules/module.modulemap", "w") as f:
            f.write(f'framework module "{name}" {{\n' + "".join(f'  header "{h}"\n' for h in names + [name + ".h"]) + "\n  export *\n}\n")
        src = f"{fw}/stub.m"
        with open(src, "w") as f:
            f.write(stubs(f"{fw}/Headers"))
        build = subprocess.run([CLANG, "-target", target, "-isysroot", f"{PLATFORMS}/{sdk}.platform/Developer/SDKs/{sdk}.sdk", "-fmodules",
                                f"-fmodules-cache-path={out}/modules", "-w", "-ferror-limit=20", "-I", f"{fw}/Headers", "-c", src, "-o", f"{fw}/stub.o"],
                               capture_output=True, text=True)
        if build.returncode:
            sys.exit(f"{name} {slice_}: {build.stderr[:4000]}")
        subprocess.run([f"{os.path.dirname(CLANG)}/llvm-ar", "--format=darwin", "rcs", f"{fw}/{name}", f"{fw}/stub.o"], check=True)
        os.remove(src), os.remove(f"{fw}/stub.o")
        plist = {"CFBundleIdentifier": f"check.{name}", "CFBundleExecutable": name, "CFBundleName": name, "CFBundlePackageType": "FMWK",
                 "CFBundleVersion": "1", "CFBundleShortVersionString": "0", "MinimumOSVersion": "16.0"}
        with open(f"{info}/Info.plist", "wb") as f:
            plistlib.dump(plist, f)
        if platform == "macos":
            os.symlink("A", f"{top}/Versions/Current")
            for n in ("Headers", "Modules", "Resources", name):
                os.symlink(f"Versions/Current/{n}", f"{top}/{n}")
        libraries.append({"LibraryIdentifier": slice_, "LibraryPath": f"{name}.framework", "BinaryPath": f"{name}.framework/{name}",
               "SupportedArchitectures": archs, "SupportedPlatform": platform})
    with open(f"{root}/Info.plist", "wb") as f:
        plistlib.dump({"AvailableLibraries": libraries, "CFBundlePackageType": "XFWK", "XCFrameworkFormatVersion": "1.0"}, f)
    print(f"{name}.xcframework: {len(libraries)} platforms, headers and trapping functions only")


main()
