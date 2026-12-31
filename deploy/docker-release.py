#!/usr/bin/env python3
"""Multi-arch Docker Buildx release, verification, and remote audit tool for Emby-Lite.

Workflow:
  1. Build linux/amd64 and linux/arm64 candidate images by digest (without touching formal tags).
  2. Verify BOTH candidates: pull by digest, check image OS/arch, boot container with fresh
     SQLite data directory and default entrypoint, check /health == 200 & status=="ok",
     check /api/web/bootstrap version == expected version, verify ffmpeg & ffprobe execute.
  3. Compose a single multi-arch manifest list from the two verified digests and push it to
     :<version> and :latest (plus optional extra tags). Never push single-arch images to formal tags.
  4. Audit remote tags to verify all tags point to the exact same manifest list digest, contain
     both linux/amd64 and linux/arm64, and match the verified candidate digests.
"""

from __future__ import annotations

import argparse
import json
import os
import platform as py_platform
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Callable, Dict, List, Optional, Sequence, Tuple

REQUIRED_PLATFORMS = ("linux/amd64", "linux/arm64")
EXPECTED_UNAME = {
    "linux/amd64": ("x86_64", "amd64"),
    "linux/arm64": ("aarch64", "arm64"),
}
DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
TOP_LEVEL_DIGEST_RE = re.compile(r"^Digest:\s+(sha256:[0-9a-f]{64})\s*$", re.MULTILINE)


class ReleaseError(RuntimeError):
    """Structured release failure carrying platform and stage context."""

    def __init__(self, message: str, *, stage: str, platform_name: str = "all") -> None:
        super().__init__(message)
        self.stage = stage
        self.platform_name = platform_name

    def format_error(self) -> str:
        return f"[docker-release][platform={self.platform_name}][stage={self.stage}] {self}"


@dataclass
class CmdResult:
    returncode: int
    stdout: str
    stderr: str


CommandRunner = Callable[[Sequence[str]], CmdResult]
HttpGetter = Callable[[str, float], Tuple[int, str]]


def default_runner(cmd: Sequence[str]) -> CmdResult:
    proc = subprocess.run(
        list(cmd),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    return CmdResult(proc.returncode, proc.stdout, proc.stderr)


def default_http_get(url: str, timeout: float = 5.0) -> Tuple[int, str]:
    req = urllib.request.Request(url, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read().decode("utf-8", errors="replace")
            return resp.status, body
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace") if exc.fp else ""
        return exc.code, body


def validate_digest(digest: str, *, label: str, stage: str, platform_name: str) -> str:
    d = (digest or "").strip()
    if not DIGEST_RE.match(d):
        raise ReleaseError(
            f"invalid or missing {label} digest: {d!r} (expected sha256:<64-hex>)",
            stage=stage,
            platform_name=platform_name,
        )
    return d


def pick_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def detect_verification_env(target_platform: str) -> Dict[str, str]:
    host_os = py_platform.system().lower()
    host_machine = py_platform.machine().lower()
    normalized_host_arch = {
        "x86_64": "amd64",
        "amd64": "amd64",
        "aarch64": "arm64",
        "arm64": "arm64",
    }.get(host_machine, host_machine)
    target_arch = target_platform.split("/")[-1]
    mode = "native" if (host_os == "linux" and normalized_host_arch == target_arch) else "qemu-emulated"
    qemu_binfmt = "n/a"
    if mode != "native":
        binfmt_path = Path("/proc/sys/fs/binfmt_misc/qemu-aarch64")
        if binfmt_path.exists():
            qemu_binfmt = "binfmt_misc/qemu-aarch64 enabled"
        else:
            qemu_binfmt = "emulated (host non-matching arch)"
    return {
        "host_os": host_os,
        "host_arch": host_machine,
        "execution_mode": mode,
        "qemu_status": qemu_binfmt,
    }


def resolve_repo_version(repo_root: Path) -> str:
    pkg_path = repo_root / "web" / "package.json"
    handler_path = repo_root / "internal" / "server" / "admin_handlers.go"

    if not pkg_path.exists():
        raise ReleaseError(f"missing {pkg_path}", stage="resolve-version")
    pkg = json.loads(pkg_path.read_text(encoding="utf-8"))
    pkg_version = str(pkg.get("version", "")).strip()
    if not pkg_version:
        raise ReleaseError("web/package.json has empty version", stage="resolve-version")

    if not handler_path.exists():
        raise ReleaseError(f"missing {handler_path}", stage="resolve-version")
    handler_text = handler_path.read_text(encoding="utf-8")
    m = re.search(r'"version"\s*:\s*"([^"]+)"', handler_text)
    if not m:
        raise ReleaseError(
            "could not find Bootstrap version in internal/server/admin_handlers.go",
            stage="resolve-version",
        )
    backend_version = m.group(1).strip()
    if pkg_version != backend_version:
        raise ReleaseError(
            f"version mismatch: web/package.json={pkg_version!r} != internal/server/admin_handlers.go={backend_version!r}",
            stage="resolve-version",
        )
    return pkg_version


def append_summary(summary_file: Optional[str], lines: Sequence[str]) -> None:
    if not summary_file:
        return
    with open(summary_file, "a", encoding="utf-8") as fh:
        fh.write("\n".join(lines) + "\n")


def verify_candidate(
    *,
    image: str,
    digest: str,
    target_platform: str,
    expected_version: str,
    timeout_sec: int = 60,
    poll_interval_sec: float = 1.0,
    runner: CommandRunner = default_runner,
    http_get: HttpGetter = default_http_get,
    port_picker: Callable[[], int] = pick_free_port,
    summary_file: Optional[str] = None,
) -> Dict[str, str]:
    if target_platform not in REQUIRED_PLATFORMS:
        raise ReleaseError(
            f"unsupported platform {target_platform!r}; expected one of {REQUIRED_PLATFORMS}",
            stage="validate",
            platform_name=target_platform,
        )
    digest = validate_digest(
        digest,
        label=f"{target_platform} candidate",
        stage="validate",
        platform_name=target_platform,
    )
    if not expected_version.strip():
        raise ReleaseError(
            "expected version must not be empty",
            stage="validate",
            platform_name=target_platform,
        )

    image_ref = f"{image}@{digest}"
    env_info = detect_verification_env(target_platform)
    print(
        f"==> Verifying candidate {image_ref} for {target_platform} "
        f"(host={env_info['host_os']}/{env_info['host_arch']}, mode={env_info['execution_mode']})"
    )

    # 1. Pull candidate by immutable digest
    pull_res = runner(["docker", "pull", "--platform", target_platform, image_ref])
    if pull_res.returncode != 0:
        raise ReleaseError(
            f"docker pull failed for {image_ref}: {(pull_res.stderr or pull_res.stdout).strip()}",
            stage="pull",
            platform_name=target_platform,
        )

    # 2. Verify pulled image metadata matches expected OS/Arch
    inspect_res = runner(
        ["docker", "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", image_ref]
    )
    if inspect_res.returncode != 0:
        raise ReleaseError(
            f"docker image inspect failed: {(inspect_res.stderr or inspect_res.stdout).strip()}",
            stage="inspect-image",
            platform_name=target_platform,
        )
    actual_platform = inspect_res.stdout.strip()
    if actual_platform != target_platform:
        raise ReleaseError(
            f"image platform mismatch: got {actual_platform!r}, expected {target_platform!r}",
            stage="inspect-image",
            platform_name=target_platform,
        )

    # 3. Boot container with default entrypoint and fresh SQLite data directory
    tmp_root = Path(tempfile.mkdtemp(prefix=f"emby-lite-verify-{target_platform.replace('/', '-')}-"))
    container_name = f"emby-lite-verify-{target_platform.replace('/', '-')}-{os.getpid()}-{int(time.time() * 1000) % 100000}"
    started = False
    try:
        for sub in ("data", "cache", "backups"):
            d = tmp_root / sub
            d.mkdir(parents=True, exist_ok=True)
            try:
                os.chmod(d, 0o777)
            except OSError:
                pass

        host_port = port_picker()
        run_res = runner(
            [
                "docker",
                "run",
                "-d",
                "--platform",
                target_platform,
                "--name",
                container_name,
                "-p",
                f"127.0.0.1:{host_port}:8096",
                "-v",
                f"{tmp_root / 'data'}:/data",
                "-v",
                f"{tmp_root / 'cache'}:/cache",
                "-v",
                f"{tmp_root / 'backups'}:/backups",
                "-e",
                "DB_TYPE=sqlite",
                image_ref,
            ]
        )
        if run_res.returncode != 0:
            raise ReleaseError(
                f"docker run failed: {(run_res.stderr or run_res.stdout).strip()}",
                stage="start-container",
                platform_name=target_platform,
            )
        started = True

        # 4. Poll /health (also fail fast if container exits unexpectedly)
        deadline = time.monotonic() + timeout_sec
        health_url = f"http://127.0.0.1:{host_port}/health"
        health_payload: Optional[dict] = None
        last_err = "no response yet"
        while time.monotonic() < deadline:
            state_res = runner(
                [
                    "docker",
                    "inspect",
                    "--format",
                    "{{.State.Running}} {{.State.ExitCode}}",
                    container_name,
                ]
            )
            if state_res.returncode == 0:
                parts = state_res.stdout.strip().split()
                if parts and parts[0].lower() == "false":
                    logs_res = runner(["docker", "logs", container_name])
                    logs = (logs_res.stdout + "\n" + logs_res.stderr).strip()
                    raise ReleaseError(
                        f"container exited prematurely (exit={parts[1] if len(parts) > 1 else '?'}):\n{logs}",
                        stage="startup",
                        platform_name=target_platform,
                    )

            try:
                status, body = http_get(health_url, 3.0)
                if status == 200:
                    data = json.loads(body)
                    if data.get("status") == "ok":
                        health_payload = data
                        break
                    last_err = f"HTTP 200 but unexpected health body: {body!r}"
                else:
                    last_err = f"HTTP {status}: {body!r}"
            except Exception as exc:  # noqa: BLE001
                last_err = str(exc)

            if poll_interval_sec > 0:
                time.sleep(poll_interval_sec)

        if health_payload is None:
            logs_res = runner(["docker", "logs", container_name])
            logs = (logs_res.stdout + "\n" + logs_res.stderr).strip()
            raise ReleaseError(
                f"/health did not become ready within {timeout_sec}s (last error: {last_err})\nContainer logs:\n{logs}",
                stage="health-check",
                platform_name=target_platform,
            )

        # 5. Verify /api/web/bootstrap returns expected version
        bootstrap_url = f"http://127.0.0.1:{host_port}/api/web/bootstrap"
        try:
            b_status, b_body = http_get(bootstrap_url, 5.0)
        except Exception as exc:  # noqa: BLE001
            raise ReleaseError(
                f"GET /api/web/bootstrap failed: {exc}",
                stage="bootstrap-check",
                platform_name=target_platform,
            ) from exc
        if b_status != 200:
            raise ReleaseError(
                f"GET /api/web/bootstrap returned HTTP {b_status}: {b_body!r}",
                stage="bootstrap-check",
                platform_name=target_platform,
            )
        try:
            b_json = json.loads(b_body)
        except json.JSONDecodeError as exc:
            raise ReleaseError(
                f"/api/web/bootstrap returned invalid JSON: {b_body!r}",
                stage="bootstrap-check",
                platform_name=target_platform,
            ) from exc
        actual_version = str(b_json.get("version", "")).strip()
        if actual_version != expected_version:
            raise ReleaseError(
                f"/api/web/bootstrap version mismatch: got {actual_version!r}, expected {expected_version!r}",
                stage="bootstrap-check",
                platform_name=target_platform,
            )

        # 6. Verify container architecture and media tools (ffmpeg / ffprobe)
        uname_res = runner(["docker", "exec", container_name, "uname", "-m"])
        if uname_res.returncode != 0:
            raise ReleaseError(
                f"uname -m inside container failed: {(uname_res.stderr or uname_res.stdout).strip()}",
                stage="arch-check",
                platform_name=target_platform,
            )
        container_arch = uname_res.stdout.strip()
        if container_arch not in EXPECTED_UNAME[target_platform]:
            raise ReleaseError(
                f"container uname -m={container_arch!r} does not match {target_platform} (expected {EXPECTED_UNAME[target_platform]})",
                stage="arch-check",
                platform_name=target_platform,
            )

        ffmpeg_res = runner(["docker", "exec", container_name, "ffmpeg", "-version"])
        if ffmpeg_res.returncode != 0 or not ffmpeg_res.stdout.strip():
            raise ReleaseError(
                f"ffmpeg -version failed inside {target_platform} container: {(ffmpeg_res.stderr or ffmpeg_res.stdout).strip()}",
                stage="ffmpeg-check",
                platform_name=target_platform,
            )
        ffmpeg_line = ffmpeg_res.stdout.strip().splitlines()[0]

        ffprobe_res = runner(["docker", "exec", container_name, "ffprobe", "-version"])
        if ffprobe_res.returncode != 0 or not ffprobe_res.stdout.strip():
            raise ReleaseError(
                f"ffprobe -version failed inside {target_platform} container: {(ffprobe_res.stderr or ffprobe_res.stdout).strip()}",
                stage="ffprobe-check",
                platform_name=target_platform,
            )
        ffprobe_line = ffprobe_res.stdout.strip().splitlines()[0]

        report = {
            "platform": target_platform,
            "digest": digest,
            "container_arch": container_arch,
            "version": actual_version,
            "health": json.dumps(health_payload, ensure_ascii=False),
            "ffmpeg": ffmpeg_line,
            "ffprobe": ffprobe_line,
            "execution_mode": env_info["execution_mode"],
            "host_arch": env_info["host_arch"],
            "qemu_status": env_info["qemu_status"],
        }
        print(f"  [PASS] {target_platform} ({container_arch}, {env_info['execution_mode']}): "
              f"/health=ok, version={actual_version}, {ffmpeg_line}")
        append_summary(
            summary_file,
            [
                f"### Candidate Verification: `{target_platform}`",
                f"- **Digest**: `{digest}`",
                f"- **Environment**: host `{env_info['host_os']}/{env_info['host_arch']}`, mode `{env_info['execution_mode']}` ({env_info['qemu_status']}), container `uname -m` = `{container_arch}`",
                f"- **Health**: HTTP 200 `{report['health']}`",
                f"- **Bootstrap Version**: `{actual_version}` (expected `{expected_version}`)",
                f"- **FFmpeg**: `{ffmpeg_line}`",
                f"- **FFprobe**: `{ffprobe_line}`",
                "",
            ],
        )
        return report
    finally:
        if started:
            runner(
                [
                    "docker",
                    "exec",
                    "-u",
                    "0",
                    container_name,
                    "sh",
                    "-c",
                    "rm -rf /data/* /cache/* /backups/* 2>/dev/null || true",
                ]
            )
            runner(["docker", "rm", "-f", container_name])
        shutil.rmtree(tmp_root, ignore_errors=True)


def inspect_remote_tag(
    image: str,
    tag: str,
    *,
    runner: CommandRunner = default_runner,
) -> Tuple[str, Dict[str, str]]:
    ref = f"{image}:{tag}"
    meta_res = runner(["docker", "buildx", "imagetools", "inspect", ref])
    if meta_res.returncode != 0:
        raise ReleaseError(
            f"failed to inspect remote tag {ref}: {(meta_res.stderr or meta_res.stdout).strip()}",
            stage="verify-remote",
        )
    digest_match = TOP_LEVEL_DIGEST_RE.search(meta_res.stdout)
    if not digest_match:
        raise ReleaseError(
            f"could not parse manifest digest from imagetools inspect output for {ref}:\n{meta_res.stdout}",
            stage="verify-remote",
        )
    list_digest = digest_match.group(1)

    raw_res = runner(["docker", "buildx", "imagetools", "inspect", "--raw", ref])
    if raw_res.returncode != 0:
        raise ReleaseError(
            f"failed to fetch raw manifest for {ref}: {(raw_res.stderr or raw_res.stdout).strip()}",
            stage="verify-remote",
        )
    try:
        manifest = json.loads(raw_res.stdout)
    except json.JSONDecodeError as exc:
        raise ReleaseError(
            f"remote raw manifest for {ref} is not valid JSON: {exc}",
            stage="verify-remote",
        ) from exc

    manifests = manifest.get("manifests")
    if not isinstance(manifests, list) or not manifests:
        raise ReleaseError(
            f"remote tag {ref} (digest {list_digest}) is NOT a multi-arch manifest list (mediaType={manifest.get('mediaType')!r})",
            stage="verify-remote",
        )

    platforms: Dict[str, str] = {}
    for entry in manifests:
        if not isinstance(entry, dict):
            continue
        annotations = entry.get("annotations") or {}
        if annotations.get("vnd.docker.reference.type") == "attestation-manifest":
            continue
        plat = entry.get("platform") or {}
        os_name = plat.get("os", "")
        arch = plat.get("architecture", "")
        if not os_name or not arch or os_name == "unknown" or arch == "unknown":
            continue
        key = f"{os_name}/{arch}"
        if plat.get("variant"):
            # Normalize linux/arm64/v8 -> linux/arm64 if variant is v8
            if not (key == "linux/arm64" and plat["variant"] == "v8"):
                key = f"{key}/{plat['variant']}"
        platforms[key] = str(entry.get("digest", "")).strip()

    return list_digest, platforms


def verify_remote_tags(
    *,
    image: str,
    tags: Sequence[str],
    expected_amd64_digest: str,
    expected_arm64_digest: str,
    runner: CommandRunner = default_runner,
    summary_file: Optional[str] = None,
) -> Dict[str, object]:
    if not tags:
        raise ReleaseError("at least one tag is required for remote verification", stage="verify-remote")
    expected_amd64 = validate_digest(
        expected_amd64_digest,
        label="expected linux/amd64",
        stage="verify-remote",
        platform_name="linux/amd64",
    )
    expected_arm64 = validate_digest(
        expected_arm64_digest,
        label="expected linux/arm64",
        stage="verify-remote",
        platform_name="linux/arm64",
    )
    expected_by_platform = {
        "linux/amd64": expected_amd64,
        "linux/arm64": expected_arm64,
    }

    observed: Dict[str, Dict[str, object]] = {}
    errors: List[str] = []

    for tag in tags:
        try:
            list_digest, platforms = inspect_remote_tag(image, tag, runner=runner)
        except ReleaseError as exc:
            errors.append(str(exc))
            observed[tag] = {"digest": None, "platforms": {}, "error": str(exc)}
            continue

        observed[tag] = {"digest": list_digest, "platforms": platforms}
        for req_plat, exp_digest in expected_by_platform.items():
            actual_digest = platforms.get(req_plat)
            if not actual_digest:
                errors.append(
                    f"tag {image}:{tag} (digest {list_digest}) is missing required platform {req_plat} "
                    f"(found platforms: {sorted(platforms.keys())})"
                )
            elif actual_digest != exp_digest:
                errors.append(
                    f"tag {image}:{tag} platform {req_plat} digest mismatch: "
                    f"remote={actual_digest}, expected={exp_digest}"
                )

    distinct_digests = {
        tag: info["digest"] for tag, info in observed.items() if info.get("digest") is not None
    }
    if len(set(distinct_digests.values())) > 1:
        summary_str = ", ".join(f"{t}={d}" for t, d in distinct_digests.items())
        errors.append(
            f"published tags do NOT point to the same manifest list digest: {summary_str}"
        )

    if errors:
        detail_lines = [
            f"  - {image}:{t} => digest={info.get('digest')}, platforms={info.get('platforms')}"
            for t, info in observed.items()
        ]
        raise ReleaseError(
            "remote manifest verification failed:\n"
            + "\n".join(f"  * {e}" for e in errors)
            + "\nObserved remote state:\n"
            + "\n".join(detail_lines),
            stage="verify-remote",
        )

    shared_digest = next(iter(distinct_digests.values()))
    print(f"==> [PASS] Remote audit verified for tags {list(tags)} -> {shared_digest}")
    for plat, d in expected_by_platform.items():
        print(f"    - {plat}: {d}")

    append_summary(
        summary_file,
        [
            "### Remote Manifest Audit",
            f"- **Tags**: {', '.join(f'`{image}:{t}`' for t in tags)}",
            f"- **Shared Manifest List Digest**: `{shared_digest}`",
            f"- **linux/amd64**: `{expected_amd64}`",
            f"- **linux/arm64**: `{expected_arm64}`",
            "",
        ],
    )
    return {"manifest_digest": shared_digest, "tags": observed}


def publish_manifest(
    *,
    image: str,
    tags: Sequence[str],
    amd64_digest: str,
    arm64_digest: str,
    runner: CommandRunner = default_runner,
    summary_file: Optional[str] = None,
) -> Dict[str, object]:
    if not tags:
        raise ReleaseError("at least one target tag is required", stage="publish-gate")
    amd64 = validate_digest(
        amd64_digest,
        label="linux/amd64",
        stage="publish-gate",
        platform_name="linux/amd64",
    )
    arm64 = validate_digest(
        arm64_digest,
        label="linux/arm64",
        stage="publish-gate",
        platform_name="linux/arm64",
    )
    if amd64 == arm64:
        raise ReleaseError(
            f"linux/amd64 and linux/arm64 digests are identical ({amd64}); refusing to publish suspect manifest",
            stage="publish-gate",
        )

    dedup_tags: List[str] = []
    for t in tags:
        t = t.strip()
        if t and t not in dedup_tags:
            dedup_tags.append(t)

    cmd = ["docker", "buildx", "imagetools", "create"]
    for t in dedup_tags:
        cmd.extend(["-t", f"{image}:{t}"])
    cmd.extend([f"{image}@{amd64}", f"{image}@{arm64}"])

    print(f"==> Publishing multi-arch manifest list for tags: {', '.join(dedup_tags)}")
    res = runner(cmd)
    if res.returncode != 0:
        # Report actual remote state of each tag in case of partial update, and give exact retry command
        tag_states = []
        for t in dedup_tags:
            try:
                d, plats = inspect_remote_tag(image, t, runner=runner)
                tag_states.append(f"  - {image}:{t} => digest={d}, platforms={plats}")
            except ReleaseError as exc:
                tag_states.append(f"  - {image}:{t} => inspect error: {exc}")
        retry_cmd = (
            f"python3 deploy/docker-release.py publish-manifest "
            f"--image {image} --tags {','.join(dedup_tags)} "
            f"--amd64-digest {amd64} --arm64-digest {arm64}"
        )
        raise ReleaseError(
            f"docker buildx imagetools create failed: {(res.stderr or res.stdout).strip()}\n"
            f"Current remote tag state:\n"
            + "\n".join(tag_states)
            + f"\nSafe retry command with verified digests:\n  {retry_cmd}",
            stage="publish-manifest",
        )

    return verify_remote_tags(
        image=image,
        tags=dedup_tags,
        expected_amd64_digest=amd64,
        expected_arm64_digest=arm64,
        runner=runner,
        summary_file=summary_file,
    )


def build_candidate_digest(
    *,
    image: str,
    target_platform: str,
    dockerfile: str,
    context: str,
    npm_registry: str,
    goproxy: str,
    runner: CommandRunner = default_runner,
) -> str:
    meta_fd, meta_path = tempfile.mkstemp(prefix="buildx-meta-", suffix=".json")
    os.close(meta_fd)
    try:
        cmd = [
            "docker",
            "buildx",
            "build",
            "--file",
            dockerfile,
            "--platform",
            target_platform,
            "--provenance=false",
            "--sbom=false",
            "--build-arg",
            f"NPM_REGISTRY={npm_registry}",
            "--build-arg",
            f"GOPROXY={goproxy}",
            "--output",
            f"type=image,name={image},push-by-digest=true,name-canonical=true,push=true",
            "--metadata-file",
            meta_path,
            context,
        ]
        print(f"==> Building {target_platform} candidate for {image}")
        res = runner(cmd)
        if res.returncode != 0:
            raise ReleaseError(
                f"docker buildx build failed:\n{res.stdout}\n{res.stderr}",
                stage="build",
                platform_name=target_platform,
            )
        meta = json.loads(Path(meta_path).read_text(encoding="utf-8"))
        digest = str(meta.get("containerimage.digest", "")).strip()
        return validate_digest(
            digest,
            label=f"{target_platform} built",
            stage="build",
            platform_name=target_platform,
        )
    finally:
        try:
            os.unlink(meta_path)
        except OSError:
            pass


def parse_tags_arg(version: Optional[str], extra_tags: Sequence[str], tags_override: Optional[str]) -> List[str]:
    if tags_override:
        return [t.strip() for t in tags_override.split(",") if t.strip()]
    tags: List[str] = []
    if version:
        tags.append(version.strip())
    tags.append("latest")
    for et in extra_tags:
        for part in et.split(","):
            p = part.strip()
            if p and p not in tags:
                tags.append(p)
    return tags


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Emby-Lite multi-arch Docker release helper")
    sub = parser.add_subparsers(dest="command", required=True)

    p_ver = sub.add_parser("check-version", help="Verify web/package.json and backend Bootstrap version match")
    p_ver.add_argument("--repo-root", default=".", help="Repository root path")

    p_vc = sub.add_parser("verify-candidate", help="Pull and smoke-test a single-platform candidate by digest")
    p_vc.add_argument("--image", required=True, help="Image repository (e.g. docker.io/hider188/emby-lite)")
    p_vc.add_argument("--digest", required=True, help="Candidate manifest digest (sha256:...)")
    p_vc.add_argument("--platform", required=True, choices=REQUIRED_PLATFORMS)
    p_vc.add_argument("--expected-version", required=True)
    p_vc.add_argument("--timeout", type=int, default=60)
    p_vc.add_argument("--summary-file", default=os.environ.get("GITHUB_STEP_SUMMARY", ""))

    p_pub = sub.add_parser("publish-manifest", help="Publish verified multi-arch manifest list and audit remote tags")
    p_pub.add_argument("--image", required=True)
    p_pub.add_argument("--version", default="")
    p_pub.add_argument("--extra-tag", action="append", default=[])
    p_pub.add_argument("--tags", default="", help="Explicit comma-separated tag list (overrides version+latest)")
    p_pub.add_argument("--amd64-digest", required=True)
    p_pub.add_argument("--arm64-digest", required=True)
    p_pub.add_argument("--summary-file", default=os.environ.get("GITHUB_STEP_SUMMARY", ""))

    p_vr = sub.add_parser("verify-remote", help="Audit remote tags for digest identity and platform coverage")
    p_vr.add_argument("--image", required=True)
    p_vr.add_argument("--tags", required=True, help="Comma-separated tags to inspect")
    p_vr.add_argument("--expected-amd64-digest", required=True)
    p_vr.add_argument("--expected-arm64-digest", required=True)
    p_vr.add_argument("--summary-file", default=os.environ.get("GITHUB_STEP_SUMMARY", ""))

    p_rel = sub.add_parser("release", help="End-to-end local multi-arch build, verify, publish, and audit")
    p_rel.add_argument("--image", default="docker.io/hider188/emby-lite")
    p_rel.add_argument("--repo-root", default=".")
    p_rel.add_argument("--dockerfile", default="deploy/Dockerfile")
    p_rel.add_argument("--extra-tag", action="append", default=[])
    p_rel.add_argument("--tags", default="", help="Explicit comma-separated tag list (for isolated testing)")
    p_rel.add_argument("--npm-registry", default="https://registry.npmjs.org")
    p_rel.add_argument("--goproxy", default="https://proxy.golang.org,direct")
    p_rel.add_argument("--timeout", type=int, default=60)
    p_rel.add_argument("--summary-file", default=os.environ.get("GITHUB_STEP_SUMMARY", ""))

    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.command == "check-version":
            version = resolve_repo_version(Path(args.repo_root))
            print(version)
            return 0
        if args.command == "verify-candidate":
            verify_candidate(
                image=args.image,
                digest=args.digest,
                target_platform=args.platform,
                expected_version=args.expected_version,
                timeout_sec=args.timeout,
                summary_file=args.summary_file or None,
            )
            return 0
        if args.command == "publish-manifest":
            tags = parse_tags_arg(args.version or None, args.extra_tag, args.tags or None)
            publish_manifest(
                image=args.image,
                tags=tags,
                amd64_digest=args.amd64_digest,
                arm64_digest=args.arm64_digest,
                summary_file=args.summary_file or None,
            )
            return 0
        if args.command == "verify-remote":
            tags = [t.strip() for t in args.tags.split(",") if t.strip()]
            verify_remote_tags(
                image=args.image,
                tags=tags,
                expected_amd64_digest=args.expected_amd64_digest,
                expected_arm64_digest=args.expected_arm64_digest,
                summary_file=args.summary_file or None,
            )
            return 0
        if args.command == "release":
            repo_root = Path(args.repo_root)
            version = resolve_repo_version(repo_root)
            amd64_digest = build_candidate_digest(
                image=args.image,
                target_platform="linux/amd64",
                dockerfile=args.dockerfile,
                context=str(repo_root),
                npm_registry=args.npm_registry,
                goproxy=args.goproxy,
            )
            arm64_digest = build_candidate_digest(
                image=args.image,
                target_platform="linux/arm64",
                dockerfile=args.dockerfile,
                context=str(repo_root),
                npm_registry=args.npm_registry,
                goproxy=args.goproxy,
            )
            verify_candidate(
                image=args.image,
                digest=amd64_digest,
                target_platform="linux/amd64",
                expected_version=version,
                timeout_sec=args.timeout,
                summary_file=args.summary_file or None,
            )
            verify_candidate(
                image=args.image,
                digest=arm64_digest,
                target_platform="linux/arm64",
                expected_version=version,
                timeout_sec=args.timeout,
                summary_file=args.summary_file or None,
            )
            tags = parse_tags_arg(version, args.extra_tag, args.tags or None)
            publish_manifest(
                image=args.image,
                tags=tags,
                amd64_digest=amd64_digest,
                arm64_digest=arm64_digest,
                summary_file=args.summary_file or None,
            )
            return 0
        parser.error(f"unknown command: {args.command}")
        return 2
    except ReleaseError as exc:
        print(exc.format_error(), file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
