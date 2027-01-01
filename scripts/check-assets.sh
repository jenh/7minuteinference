#!/usr/bin/env bash
set -euo pipefail

# Verify all external model URLs and upstream release asset patterns used by 7mi.
# Runs HEAD requests only (no large downloads) so it is safe to run weekly in CI.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

python3 - "${REPO_ROOT}" <<'PY'
import glob
import json
import os
import sys
import urllib.error
import urllib.request

repo_root = sys.argv[1]
failures = []


def check_url_head(label, url):
    req = urllib.request.Request(
        url,
        method="HEAD",
        headers={"User-Agent": "7minuteinference-asset-check/0.1"},
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            if 200 <= resp.status < 400:
                print(f"[ok]   {label}: {resp.status} {url}")
            else:
                msg = f"{label}: HTTP {resp.status} {url}"
                print(f"[fail] {msg}")
                failures.append(msg)
    except urllib.error.HTTPError as e:
        # Some hosts reject HEAD with 405; fall back to a 0-byte ranged GET.
        if e.code == 405:
            greq = urllib.request.Request(
                url,
                headers={"User-Agent": "7minuteinference-asset-check/0.1", "Range": "bytes=0-0"},
            )
            try:
                with urllib.request.urlopen(greq, timeout=20) as resp:
                    print(f"[ok]   {label}: {resp.status} (ranged GET) {url}")
                    return
            except Exception as inner:
                msg = f"{label}: {inner} ({url})"
                print(f"[fail] {msg}")
                failures.append(msg)
                return
        msg = f"{label}: HTTP {e.code} {url}"
        print(f"[fail] {msg}")
        failures.append(msg)
    except Exception as e:
        msg = f"{label}: {e} ({url})"
        print(f"[fail] {msg}")
        failures.append(msg)


def fetch_json(url):
    req = urllib.request.Request(
        url,
        headers={
            "Accept": "application/vnd.github+json",
            "User-Agent": "7minuteinference-asset-check/0.1",
        },
    )
    with urllib.request.urlopen(req, timeout=25) as resp:
        return json.load(resp)


print("=== Profile model URLs ===")
profile_paths = sorted(glob.glob(os.path.join(repo_root, "internal", "profile", "profiles", "*.json")))
seen = set()
for p in profile_paths:
    with open(p, "r", encoding="utf-8") as f:
        prof = json.load(f)
    for m in prof.get("models", []):
        for label, url in [(f"{prof['name']}/{m['id']}", m.get("sourceURL", ""))] + [
            (f"{prof['name']}/{m['id']}/{ef['filename']}", ef.get("sourceURL", ""))
            for ef in m.get("extraFiles", [])
        ]:
            if not url or url in seen:
                continue
            seen.add(url)
            check_url_head(label, url)

print("\n=== Upstream release assets ===")
# 1. go.dev JSON feed
try:
    releases = fetch_json("https://go.dev/dl/?mode=json")
    for arch in ("amd64", "arm64"):
        found = any(
            rel.get("stable")
            and any(
                f.get("os") == "linux"
                and f.get("arch") == arch
                and f.get("kind") == "archive"
                and len((f.get("sha256") or "").strip()) == 64
                for f in rel.get("files", [])
            )
            for rel in releases
        )
        if found:
            print(f"[ok]   go.dev linux/{arch} archive + sha256")
        else:
            msg = f"go.dev missing stable linux/{arch} archive with sha256"
            print(f"[fail] {msg}")
            failures.append(msg)
except Exception as e:
    msg = f"go.dev JSON feed failed: {e}"
    print(f"[fail] {msg}")
    failures.append(msg)

# 2. mostlygeek/llama-swap
try:
    rel = fetch_json("https://api.github.com/repos/mostlygeek/llama-swap/releases/latest")
    assets = [a.get("name", "") for a in rel.get("assets", [])]
    for arch in ("amd64", "arm64"):
        suffix = f"_linux_{arch}.tar.gz"
        matches = [n for n in assets if n.endswith(suffix)]
        if matches:
            print(f"[ok]   llama-swap {rel.get('tag_name')} linux/{arch}: {matches[0]}")
        else:
            msg = f"llama-swap missing asset matching *{suffix}"
            print(f"[fail] {msg}")
            failures.append(msg)
except Exception as e:
    msg = f"llama-swap release check failed: {e}"
    print(f"[fail] {msg}")
    failures.append(msg)

# 3. ggml-org/llama.cpp (scan newest 10 releases because latest can briefly omit pre-built assets)
try:
    releases = fetch_json("https://api.github.com/repos/ggml-org/llama.cpp/releases?per_page=10")
    found_msg = ""
    for rel in releases:
        assets = [a.get("name", "") for a in rel.get("assets", [])]
        matches = [
            n
            for n in assets
            if n.startswith("llama-")
            and (n.endswith("-bin-ubuntu-x64.tar.gz") or n.endswith("-bin-ubuntu-x64.zip"))
            and not any(tag in n.lower() for tag in ("vulkan", "cuda", "rocm", "openvino", "sycl", "kompute", "musa", "hip"))
        ]
        if matches:
            found_msg = f"llama.cpp {rel.get('tag_name')} CPU x64: {matches[0]}"
            break
    if found_msg:
        print(f"[ok]   {found_msg}")
    else:
        latest = releases[0] if releases else {}
        cands = [a.get("name", "") for a in latest.get("assets", []) if "ubuntu" in a.get("name", "").lower()][:10]
        msg = f"llama.cpp missing plain CPU *-bin-ubuntu-x64.(tar.gz|zip) in newest 10 releases (latest candidates: {cands})"
        print(f"[fail] {msg}")
        failures.append(msg)
except Exception as e:
    msg = f"llama.cpp release check failed: {e}"
    print(f"[fail] {msg}")
    failures.append(msg)

if failures:
    print(f"\nFAILED ({len(failures)} issue(s)):")
    for item in failures:
        print(f"  - {item}")
    sys.exit(1)

print("\nALL ASSET CHECKS PASSED")
PY
