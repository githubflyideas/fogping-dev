#!/usr/bin/env python3
"""Writes the public source tree, without tests, from the committed state of this repository.

Usage: python3 scripts/public/export.py <empty output directory>

Every edit must find its text exactly once, so a changed document fails the export instead of leaking a reference.
"""
import io
import pathlib
import re
import subprocess
import sys
import tarfile

PRIVATE = re.compile(
    r"(_test\.go$|(^|/)testdata/|^browser/|(^|/)test_[^/]+\.(py|rb)$|(^|/)test\.sh$|^scripts/(gocyclo|public/)"
    r"|^\.github/workflows/(quality|staticcheck|fuzz|plugins)\.yml$)"
)


def edit(root, name, old, new, flags=re.M):
    path = root / name
    text = path.read_text(encoding="utf-8")
    found = len(re.findall(old, text, flags))
    if found != 1:
        sys.exit(f"{name}: expected one match of {old!r}, found {found}")
    path.write_text(re.sub(old, lambda _: new, text, flags=flags), encoding="utf-8")


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    repo = pathlib.Path(__file__).resolve().parents[2]
    out = pathlib.Path(sys.argv[1]).resolve()
    out.mkdir(parents=True, exist_ok=True)
    if any(out.iterdir()):
        sys.exit(f"{out} is not empty")
    archive = subprocess.run(["git", "-C", str(repo), "archive", "HEAD"], check=True, capture_output=True).stdout
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        tar.extractall(out, members=[m for m in tar.getmembers() if m.isfile() and not PRIVATE.search(m.name)])
    (out / ".github" / "workflows" / "build.yml").write_bytes((repo / "scripts" / "public" / "build.yml").read_bytes())

    edit(out, ".goreleaser.yaml", r"^    - go test \./\.\.\.\n", "")
    edit(out, ".github/PULL_REQUEST_TEMPLATE.md", r"^- \[ \] `go test \./\.\.\.` passes$", "- [ ] `go build ./...` passes")
    edit(out, "CONTRIBUTING.md", r"^## Building and testing$", "## Building")
    edit(out, "CONTRIBUTING.md", r"^go test \./\.\.\.\n", "")
    edit(out, "CONTRIBUTING.md", r"^CI also runs.*?(?=^External probers)", "", re.M | re.S)
    edit(out, "CONTRIBUTING.md", r"^- One topic per pull request, with a test where the change can be tested\.$", "- One topic per pull request.")
    edit(out, "CONTRIBUTING.md", r" in `static/index\.html`;\n  `i18n_test\.go` checks that no key is missing\.", " in `static/index.html`.")
    edit(out, "docs/API.md", r"^A test \(`TestOpenAPIMatchesRoutes`\) fails.*\n", "")
    edit(out, "docs/API.md", r"^These are enforced by tests \(`api_test\.go`\):.*\n\n", "")
    edit(out, "docs/openapi.yaml", r"\n\n    `openapi_test\.go` \(`TestOpenAPIMatchesRoutes`\) fails when this file and the\n    routes the code registers differ\.", "")
    edit(out, "docs/PROBE-PROTOCOL.md", r"^fogping runs both files in its own tests \(`conformance_test\.go`\); a library for\nanother language should run them the same way\.", "A library for another language should check itself against these files.")
    edit(out, "docs/GUIDE.md", r"^go test \./\.\.\.\n", "")

    # The traceroute prober keeps its tests inline, as the last block of the file.
    edit(out, "plugins/traceroute/src/main.rs", r"\n^#\[cfg\(test\)\]\n.*\Z", "", re.M | re.S)
    for makefile, command in (("plugins/traceroute/Makefile", "cargo test --locked"), ("plugins/ldap/Makefile", "go test ./...")):
        edit(out, makefile, rf"^test:\n\t{re.escape(command)}\n\n", "")
        edit(out, makefile, r"^\.PHONY: test clean$", ".PHONY: clean")
    edit(out, "plugins/traceroute/README.md", r"^make test +# cargo test --locked\n", "")
    edit(out, "plugins/traceroute/README.md", r"^The tests send to `127\.0\.0\.1`.*?(?=^## )", "", re.M | re.S)
    for name in ("plugins/ldap/README.md", "plugins/smtp/README.md", "plugins/dns/README.md", "plugins/ssh/README.md"):
        path = out / name
        text = path.read_text(encoding="utf-8")
        # Drop each section that describes the tests: a heading with a test command or test file in its body.
        parts = re.split(r"(?m)^(?=## )", text)
        kept = [p for p in parts if not re.search(r"test_probe|main_test\.go|^make test$|^\./test\.sh$", p, re.M)]
        if len(kept) == len(parts):
            sys.exit(f"{name}: no test section found")
        path.write_text("".join(kept), encoding="utf-8")

    # The LDAP prober imports asn1-ber directly only in its test, so it is an indirect requirement here.
    edit(out, "plugins/ldap/go.mod", r"require \(\n\tgithub\.com/go-asn1-ber/asn1-ber (v\S+)\n\tgithub\.com/go-ldap/ldap/v3 (v\S+)\n\)", "require github.com/go-ldap/ldap/v3 v3.4.15")
    edit(out, "plugins/ldap/go.mod", r"^\tgithub\.com/google/uuid ", "\tgithub.com/go-asn1-ber/asn1-ber v1.5.8 // indirect\n\tgithub.com/google/uuid ")

    edit(out, ".github/dependabot.yml", r'  - package-ecosystem: npm\n    directory: "/browser"\n.*?(?=  - package-ecosystem: docker)', "", re.M | re.S)


if __name__ == "__main__":
    main()
