"""Cross-repository release regression, with no provider/network writes.

Run explicitly with a real, already-built Warpctl and the MMM source checkout:
  python3 -B all/mmm_release_inputs_test.py --warpctl /path/to/warpctl --mmm /path/to/mmm

The canonical release command, Warpctl, all three Makefiles and network-stats
generator are real. Package/compiler/browser/image boundaries are fixtures;
the feed is a deterministic in-process fetch, never the production service.
"""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest


RUN = Path(__file__).with_name("run.sh")

BOUNDARY = r'''
import json, os, pathlib, shutil, subprocess, sys
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with open(os.environ["EVENTS"], "a") as stream:
    stream.write(json.dumps({"name": name, "args": args,
        "preserve": os.environ.get("UR_PRESERVE_NETWORK_STATS"),
        "gowork": os.environ.get("GOWORK")}) + "\n")
if name + ":" + " ".join(args) == os.environ.get("FAIL_COMMAND"):
    sys.exit(37)
if name == "make":
    if args == ["warp_build_image"]:
        pathlib.Path(os.environ["PUBLISHED"]).write_text("fixture image only\n")
        sys.exit(0)
    os.execv(os.environ["REAL_MAKE"], [os.environ["REAL_MAKE"], *args])
if name == "node" and args == ["../react/scripts/generate-network-stats.mjs"]:
    os.execv(os.environ["REAL_NODE"], [os.environ["REAL_NODE"], "--import",
        os.environ["FETCH_PRELOAD"], *args])
if name == "node" and args[:1] == ["scripts/stage-build.mjs"]:
    shutil.copytree(args[1], args[2])
if name == "npx" and args == ["astro", "build"]:
    pathlib.Path("dist").mkdir(exist_ok=True)
    snapshot = pathlib.Path("../react/src/data/networkStats.js")
    page = snapshot if snapshot.exists() else pathlib.Path("../react/page.txt")
    pathlib.Path("dist/index.html").write_bytes(page.read_bytes())
if name == "go" and args[:1] == ["build"]:
    target = pathlib.Path(args[args.index("-o") + 1])
    target.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(os.environ["REAL_WARPCTL"], target / "mmm")
'''


def image_sites():
    """The sites the service's own Makefile stages into its image, by their staged names."""
    declared = re.findall(r"^HASHED_ASSET_SITES := (.+)$", (MMM / "mmm/Makefile").read_text(), re.M)
    if len(declared) != 1:
        raise AssertionError("mmm/Makefile no longer declares its sites in one HASHED_ASSET_SITES line")
    return declared[0].split()


class MmmReleaseInputs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="mmm-release-inputs-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.service = self.root / "mmm/mmm"
        self.build = self.root / "build"
        self.build.mkdir()
        # ur.io is staged under its preview name and renders the frozen network
        # stats here; every other site renders a page of its own.
        self.pages = {site: self.root / "mmm" / site / "react/page.txt"
                      for site in image_sites() if site != "preview.ur.io"}
        for relative in ("mmm/Makefile", "mmm/go.mod", "ur.io/astro/Makefile",
                         *(site + "/astro/Makefile" for site in self.pages),
                         "ur.io/react/scripts/generate-network-stats.mjs",
                         "ur.io/react/src/data/networkStatsFeed.js", "sidecar.ur.io/promoted.py"):
            target = self.root / "mmm" / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(MMM / relative, target)
        for site, page in self.pages.items():
            page.parent.mkdir(parents=True)
            page.write_text(site + "\n")
        # Nothing is promoted here, so the real promoted.py stages an empty key origin.
        (self.root / "mmm/bringyour.com/res/emails").mkdir(parents=True)
        (self.root / "mmm/bringyour.com/.well-known").mkdir()
        (self.root / "mmm/bringyour.com/.well-known/assetlinks.json").write_text("[]\n")
        (self.root / "mmm/ur.io/react/package.json").write_text('{"type":"module"}\n')
        self.snapshot = self.root / "mmm/ur.io/react/src/data/networkStats.js"
        self.snapshot.write_text("// previous candidate snapshot\n")
        self.preload = self.root / "fetch.mjs"
        self.preload.write_text('''import { appendFileSync } from "node:fs";
globalThis.fetch = async () => {
  appendFileSync(process.env.FETCHES, "fetch\\n");
  return { ok: true, json: async () => ({ online_providers: 12, countries: 3, total_networks: 45 }) };
};
''')
        fake = self.root / "bin"
        fake.mkdir()
        for name in ("make", "node", "npm", "npx", "go", "pip", "govulncheck", "docker"):
            command = fake / name
            command.write_text(f"#!{sys.executable}\n" + BOUNDARY)
            command.chmod(0o755)
        (fake / "warpctl").symlink_to(WARPCTL)
        nvm = self.root / "nvm"
        nvm.mkdir()
        (nvm / "nvm.sh").write_text("nvm() { return 0; }\n")
        (self.root / "warp.json").write_text(json.dumps({"dockerNamespace": "fixture"}))
        (self.root / "version.json").write_text(json.dumps({
            "stagedVersion": "2026.10.17", "stagedVersionCode": 1230}))
        # what fetch-promoted-sidecar leaves while no release of ur is published
        releases = self.root / ".release-checkpoints"
        (releases / "ur-site").mkdir(parents=True)
        (releases / "ur-site/none").write_text("no release of ur is published\n")
        self.events = self.root / "events.jsonl"
        self.fetches = self.root / "fetches"
        self.published = self.root / "published"
        # Deliberately do not inherit host Warp/auth/build settings.
        self.env = {"PATH": str(fake) + os.pathsep + os.defpath,
                    "REAL_MAKE": shutil.which("make"), "REAL_NODE": shutil.which("node"),
                    "REAL_WARPCTL": str(WARPCTL), "FETCH_PRELOAD": str(self.preload),
                    "FETCHES": str(self.fetches), "EVENTS": str(self.events),
                    "PUBLISHED": str(self.published), "NVM_DIR": str(nvm),
                    "UR_BROWSER_RELEASES": str(releases),
                    "WARP_HOME": str(self.root), "BUILD_HOME": str(self.build),
                    "BUILD_ENV": "main", "mmm_go_work_dir": str(self.root / "workspace"),
                    "PUBLIC_WALLETCONNECT_PROJECT_ID": "synthetic-public-project",
                    "PUBLIC_STRIPE_PUBLISHABLE_KEY": "", "MAKEFLAGS": ""}
        commands = [line for line in RUN.read_text().splitlines()
                    if line.startswith('(cd $BUILD_HOME && GOWORK=') and '"$WARP_HOME/mmm/mmm/Makefile")' in line]
        self.assertEqual(len(commands), 1, "must exercise exactly the canonical final MMM command")
        self.command = commands[0]

    def run_shell(self, source, **overrides):
        return subprocess.run(["zsh", "-f", "-c", source], env={**self.env, **overrides},
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              timeout=40)

    def read_events(self):
        return [json.loads(line) for line in self.events.read_text().splitlines()]

    def staged(self):
        return {site: (self.service / "build" / site / "index.html").read_bytes() for site in image_sites()}

    def test_candidate_refresh_then_canonical_warp_build_preserves_snapshot(self):
        candidate = '(cd "$WARP_HOME/mmm/mmm" && URNETWORK_ROOT="$BUILD_HOME" make check)'
        self.assertIn(candidate, RUN.read_text(), "candidate generation must remain enabled")
        result = self.run_shell(candidate)
        self.assertEqual(result.returncode, 0, result.stdout)
        frozen = self.snapshot.read_bytes()
        self.assertIn(b'"providers": 12', frozen)
        self.assertEqual(self.fetches.read_text(), "fetch\n")
        self.assertFalse(self.published.exists())
        # This changes the feed result so the before-fix control cannot pass
        # accidentally just because both generators saw the same live values.
        self.preload.write_text(self.preload.read_text().replace("providers: 12", "providers: 987"))
        result = self.run_shell(self.command + '\nresult=$?\n'
            '[[ "$UR_PRESERVE_NETWORK_STATS" == caller-value ]] || exit 53\nexit $result',
            UR_PRESERVE_NETWORK_STATS="caller-value")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(self.snapshot.read_bytes(), frozen, "post-seal Warp/Make changed the snapshot")
        self.assertEqual(self.fetches.read_text(), "fetch\n", "final build fetched the live feed")
        self.assertEqual(self.staged(), {"preview.ur.io": frozen,
                                         **{site: page.read_bytes() for site, page in self.pages.items()}})
        self.assertTrue(self.published.is_file())
        events = self.read_events()
        final_make = next(event for event in events if event["name"] == "make" and event["args"] == ["all"])
        self.assertEqual(final_make["preserve"], "1", "Warpctl discarded the canonical environment")
        generator = [event for event in events if event["name"] == "node" and
                     event["args"] == ["../react/scripts/generate-network-stats.mjs"]]
        self.assertEqual([event["preserve"] for event in generator], [None, "1"])
        self.assertEqual(generator[-1]["gowork"], "off", "site helper lost its module isolation")
        scans = [event for event in events if event["name"] == "govulncheck"]
        self.assertEqual(len(scans), 2, "both Linux binaries must retain the vulnerability gate")

    def test_each_site_the_image_serves_is_an_input_of_the_final_build(self):
        result = self.run_shell(self.command)
        self.assertEqual(result.returncode, 0, result.stdout)
        staged = self.staged()
        self.assertIn("ww.dev", self.pages)
        receipt = next(line for line in RUN.read_text().splitlines() if line.startswith("MMM_CANDIDATE_RECEIPT="))
        for site in staged:
            self.assertIn('"$WARP_HOME/mmm/mmm/build/' + site + '"', receipt, "the candidate receipt leaves a site out")
        for site, page in self.pages.items():
            with self.subTest(site=site):
                self.published.unlink()
                page.write_text("changed " + site + "\n")
                result = self.run_shell(self.command)
                self.assertEqual(result.returncode, 0, result.stdout)
                staged[site] = page.read_bytes()
                self.assertEqual(self.staged(), staged, "a change only in " + site + " must reach its staged site and no other")
                self.assertTrue(self.published.is_file())

    def test_a_missing_site_prevents_image_publication(self):
        for site in self.pages:
            with self.subTest(site=site):
                makefile = self.root / "mmm" / site / "astro/Makefile"
                content = makefile.read_bytes()
                makefile.unlink()
                result = self.run_shell(self.command)
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertFalse(self.published.exists())
                makefile.write_bytes(content)

    def test_real_generator_failure_prevents_image_publication(self):
        parser = self.root / "mmm/ur.io/react/src/data/networkStatsFeed.js"
        # Its exports stay, or the generator would fail for a missing name instead.
        parser.write_text("throw new Error('synthetic generator dependency failure');\n" + parser.read_text())
        result = self.run_shell(self.command)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("synthetic generator dependency failure", result.stdout, "the build stopped before the generator")
        self.assertFalse(self.published.exists())
        self.assertFalse(any(event["name"] == "govulncheck" for event in self.read_events()))

    def test_vulnerability_failure_prevents_image_publication(self):
        first_binary = str(self.service / "build/linux/amd64/mmm")
        result = self.run_shell(self.command, FAIL_COMMAND="govulncheck:-mode=binary " + first_binary)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertFalse(self.published.exists())
        self.assertTrue(any(event["name"] == "govulncheck" for event in self.read_events()))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--warpctl", type=Path, required=True)
    parser.add_argument("--mmm", type=Path, required=True)
    args, remaining = parser.parse_known_args()
    WARPCTL, MMM = args.warpctl.resolve(), args.mmm.resolve()
    if not WARPCTL.is_file() or not (MMM / "mmm/Makefile").is_file():
        parser.error("real Warpctl binary and MMM source checkout are required; no skipped coverage")
    unittest.main(argv=[sys.argv[0], *remaining])
