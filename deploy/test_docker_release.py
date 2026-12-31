#!/usr/bin/env python3
"""Unit and contract tests for Emby-Lite multi-arch Docker release pipeline."""

from __future__ import annotations

import importlib.util
import json
import sys
import unittest
from pathlib import Path
from typing import Dict, List, Sequence, Tuple

DEPLOY_DIR = Path(__file__).resolve().parent
REPO_ROOT = DEPLOY_DIR.parent

spec = importlib.util.spec_from_file_location("docker_release", DEPLOY_DIR / "docker-release.py")
assert spec and spec.loader
dr = importlib.util.module_from_spec(spec)
sys.modules["docker_release"] = dr
spec.loader.exec_module(dr)

AMD64_DIGEST = "sha256:" + "a" * 64
ARM64_DIGEST = "sha256:" + "b" * 64
LIST_DIGEST_1 = "sha256:" + "1" * 64
LIST_DIGEST_2 = "sha256:" + "2" * 64


def make_manifest_list(entries: List[Tuple[str, str, str]]) -> str:
    return json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": digest,
                    "platform": {"os": os_name, "architecture": arch},
                }
                for os_name, arch, digest in entries
            ],
        }
    )


class CandidateVerificationTests(unittest.TestCase):
    def _make_happy_runner(self, target_platform: str):
        calls: List[List[str]] = []
        uname = "x86_64" if target_platform == "linux/amd64" else "aarch64"

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            c = list(cmd)
            calls.append(c)
            if c[:2] == ["docker", "pull"]:
                return dr.CmdResult(0, "Pulled\n", "")
            if c[:3] == ["docker", "image", "inspect"]:
                return dr.CmdResult(0, f"{target_platform}\n", "")
            if c[:2] == ["docker", "run"]:
                return dr.CmdResult(0, "cid123\n", "")
            if c[:2] == ["docker", "inspect"]:
                return dr.CmdResult(0, "true 0\n", "")
            if c[:2] == ["docker", "exec"] and "uname" in c:
                return dr.CmdResult(0, f"{uname}\n", "")
            if c[:2] == ["docker", "exec"] and "ffmpeg" in c:
                return dr.CmdResult(0, "ffmpeg version 6.1.2 Copyright\n", "")
            if c[:2] == ["docker", "exec"] and "ffprobe" in c:
                return dr.CmdResult(0, "ffprobe version 6.1.2 Copyright\n", "")
            if c[:2] == ["docker", "exec"]:
                return dr.CmdResult(0, "", "")
            if c[:2] == ["docker", "rm"]:
                return dr.CmdResult(0, "cid123\n", "")
            return dr.CmdResult(0, "", "")

        return runner, calls

    def test_verify_candidate_happy_path_amd64_and_arm64(self) -> None:
        for plat, digest in (("linux/amd64", AMD64_DIGEST), ("linux/arm64", ARM64_DIGEST)):
            runner, calls = self._make_happy_runner(plat)

            def http_get(url: str, _timeout: float) -> Tuple[int, str]:
                if url.endswith("/health"):
                    return 200, json.dumps({"status": "ok", "database": "sqlite", "cache": "memory"})
                if url.endswith("/api/web/bootstrap"):
                    return 200, json.dumps({"version": "0.3.57", "initialized": False})
                raise AssertionError(f"unexpected url: {url}")

            report = dr.verify_candidate(
                image="docker.io/hider188/emby-lite",
                digest=digest,
                target_platform=plat,
                expected_version="0.3.57",
                timeout_sec=5,
                poll_interval_sec=0.0,
                runner=runner,
                http_get=http_get,
                port_picker=lambda: 18096,
            )
            self.assertEqual(report["platform"], plat)
            self.assertEqual(report["version"], "0.3.57")
            self.assertIn("ffmpeg version", report["ffmpeg"])
            self.assertIn("ffprobe version", report["ffprobe"])
            # Ensure cleanup always ran
            self.assertTrue(any(c[:2] == ["docker", "rm"] for c in calls))

    def test_verify_candidate_fails_fast_on_exec_format_error_exit(self) -> None:
        calls: List[List[str]] = []

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            c = list(cmd)
            calls.append(c)
            if c[:2] == ["docker", "pull"]:
                return dr.CmdResult(0, "", "")
            if c[:3] == ["docker", "image", "inspect"]:
                return dr.CmdResult(0, "linux/arm64\n", "")
            if c[:2] == ["docker", "run"]:
                return dr.CmdResult(0, "cid-bad\n", "")
            if c[:2] == ["docker", "inspect"]:
                return dr.CmdResult(0, "false 126\n", "")
            if c[:2] == ["docker", "logs"]:
                return dr.CmdResult(0, "", "exec /usr/local/bin/emby-lite: exec format error\n")
            return dr.CmdResult(0, "", "")

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.verify_candidate(
                image="docker.io/hider188/emby-lite",
                digest=ARM64_DIGEST,
                target_platform="linux/arm64",
                expected_version="0.3.57",
                timeout_sec=5,
                poll_interval_sec=0.0,
                runner=runner,
                http_get=lambda _u, _t: (500, ""),
                port_picker=lambda: 18097,
            )
        self.assertEqual(ctx.exception.platform_name, "linux/arm64")
        self.assertEqual(ctx.exception.stage, "startup")
        self.assertIn("exec format error", str(ctx.exception))
        # Must clean up container even on failure
        self.assertTrue(any(c[:2] == ["docker", "rm"] for c in calls))

    def test_verify_candidate_fails_on_bootstrap_version_mismatch(self) -> None:
        runner, _ = self._make_happy_runner("linux/amd64")

        def http_get(url: str, _timeout: float) -> Tuple[int, str]:
            if url.endswith("/health"):
                return 200, json.dumps({"status": "ok"})
            return 200, json.dumps({"version": "0.3.56"})

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.verify_candidate(
                image="docker.io/hider188/emby-lite",
                digest=AMD64_DIGEST,
                target_platform="linux/amd64",
                expected_version="0.3.57",
                timeout_sec=5,
                poll_interval_sec=0.0,
                runner=runner,
                http_get=http_get,
                port_picker=lambda: 18098,
            )
        self.assertEqual(ctx.exception.stage, "bootstrap-check")
        self.assertEqual(ctx.exception.platform_name, "linux/amd64")

    def test_verify_candidate_fails_when_ffmpeg_or_ffprobe_broken(self) -> None:
        base_runner, _ = self._make_happy_runner("linux/arm64")

        def broken_ffprobe(cmd: Sequence[str]) -> dr.CmdResult:
            if "ffprobe" in cmd:
                return dr.CmdResult(127, "", "ffprobe: not found")
            return base_runner(cmd)

        def http_get(url: str, _timeout: float) -> Tuple[int, str]:
            if url.endswith("/health"):
                return 200, json.dumps({"status": "ok"})
            return 200, json.dumps({"version": "0.3.57"})

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.verify_candidate(
                image="docker.io/hider188/emby-lite",
                digest=ARM64_DIGEST,
                target_platform="linux/arm64",
                expected_version="0.3.57",
                timeout_sec=5,
                poll_interval_sec=0.0,
                runner=broken_ffprobe,
                http_get=http_get,
                port_picker=lambda: 18099,
            )
        self.assertEqual(ctx.exception.stage, "ffprobe-check")
        self.assertEqual(ctx.exception.platform_name, "linux/arm64")


class PublishAndRemoteAuditTests(unittest.TestCase):
    def test_publish_blocks_when_arm64_missing(self) -> None:
        calls: List[List[str]] = []

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            calls.append(list(cmd))
            return dr.CmdResult(0, "", "")

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.publish_manifest(
                image="docker.io/hider188/emby-lite",
                tags=["0.3.57", "latest"],
                amd64_digest=AMD64_DIGEST,
                arm64_digest="",
                runner=runner,
            )
        self.assertEqual(ctx.exception.stage, "publish-gate")
        self.assertEqual(ctx.exception.platform_name, "linux/arm64")
        # Formal tags MUST NOT be touched
        self.assertEqual(calls, [])

    def test_publish_blocks_when_digests_identical(self) -> None:
        calls: List[List[str]] = []

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.publish_manifest(
                image="docker.io/hider188/emby-lite",
                tags=["0.3.57", "latest"],
                amd64_digest=AMD64_DIGEST,
                arm64_digest=AMD64_DIGEST,
                runner=lambda c: (calls.append(list(c)), dr.CmdResult(0, "", ""))[1],
            )
        self.assertEqual(ctx.exception.stage, "publish-gate")
        self.assertEqual(calls, [])

    def test_verify_remote_fails_on_tag_digest_mismatch(self) -> None:
        raw = make_manifest_list([("linux", "amd64", AMD64_DIGEST), ("linux", "arm64", ARM64_DIGEST)])

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            ref = cmd[-1]
            if "--raw" in cmd:
                return dr.CmdResult(0, raw, "")
            digest = LIST_DIGEST_1 if ref.endswith(":0.3.57") else LIST_DIGEST_2
            return dr.CmdResult(0, f"Name: {ref}\nDigest: {digest}\n", "")

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.verify_remote_tags(
                image="docker.io/hider188/emby-lite",
                tags=["0.3.57", "latest"],
                expected_amd64_digest=AMD64_DIGEST,
                expected_arm64_digest=ARM64_DIGEST,
                runner=runner,
            )
        self.assertEqual(ctx.exception.stage, "verify-remote")
        self.assertIn("do NOT point to the same manifest list digest", str(ctx.exception))
        self.assertIn(LIST_DIGEST_1, str(ctx.exception))
        self.assertIn(LIST_DIGEST_2, str(ctx.exception))

    def test_verify_remote_fails_when_arm64_missing_from_manifest(self) -> None:
        raw_amd64_only = make_manifest_list([("linux", "amd64", AMD64_DIGEST)])

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            ref = cmd[-1]
            if "--raw" in cmd:
                return dr.CmdResult(0, raw_amd64_only, "")
            return dr.CmdResult(0, f"Name: {ref}\nDigest: {LIST_DIGEST_1}\n", "")

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.verify_remote_tags(
                image="docker.io/hider188/emby-lite",
                tags=["0.3.57", "latest"],
                expected_amd64_digest=AMD64_DIGEST,
                expected_arm64_digest=ARM64_DIGEST,
                runner=runner,
            )
        self.assertEqual(ctx.exception.stage, "verify-remote")
        self.assertIn("missing required platform linux/arm64", str(ctx.exception))

    def test_publish_partial_failure_reports_state_and_retry_command(self) -> None:
        raw = make_manifest_list([("linux", "amd64", AMD64_DIGEST), ("linux", "arm64", ARM64_DIGEST)])

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            if "create" in cmd:
                return dr.CmdResult(1, "", "502 Bad Gateway pushing :latest")
            ref = cmd[-1]
            if "--raw" in cmd:
                return dr.CmdResult(0, raw, "")
            digest = LIST_DIGEST_1 if ref.endswith(":0.3.57") else LIST_DIGEST_2
            return dr.CmdResult(0, f"Name: {ref}\nDigest: {digest}\n", "")

        with self.assertRaises(dr.ReleaseError) as ctx:
            dr.publish_manifest(
                image="docker.io/hider188/emby-lite",
                tags=["0.3.57", "latest"],
                amd64_digest=AMD64_DIGEST,
                arm64_digest=ARM64_DIGEST,
                runner=runner,
            )
        msg = str(ctx.exception)
        self.assertEqual(ctx.exception.stage, "publish-manifest")
        self.assertIn("Safe retry command", msg)
        self.assertIn(AMD64_DIGEST, msg)
        self.assertIn(ARM64_DIGEST, msg)
        self.assertIn(LIST_DIGEST_1, msg)
        self.assertIn(LIST_DIGEST_2, msg)

    def test_publish_and_audit_happy_path(self) -> None:
        calls: List[List[str]] = []
        raw = make_manifest_list([("linux", "amd64", AMD64_DIGEST), ("linux", "arm64", ARM64_DIGEST)])

        def runner(cmd: Sequence[str]) -> dr.CmdResult:
            calls.append(list(cmd))
            if "create" in cmd:
                return dr.CmdResult(0, f"{LIST_DIGEST_1}\n", "")
            ref = cmd[-1]
            if "--raw" in cmd:
                return dr.CmdResult(0, raw, "")
            return dr.CmdResult(0, f"Name: {ref}\nDigest: {LIST_DIGEST_1}\n", "")

        result = dr.publish_manifest(
            image="docker.io/hider188/emby-lite",
            tags=["0.3.57", "latest"],
            amd64_digest=AMD64_DIGEST,
            arm64_digest=ARM64_DIGEST,
            runner=runner,
        )
        self.assertEqual(result["manifest_digest"], LIST_DIGEST_1)
        create_calls = [c for c in calls if "create" in c]
        self.assertEqual(len(create_calls), 1)
        self.assertIn(f"docker.io/hider188/emby-lite@{AMD64_DIGEST}", create_calls[0])
        self.assertIn(f"docker.io/hider188/emby-lite@{ARM64_DIGEST}", create_calls[0])


class RepoContractTests(unittest.TestCase):
    def test_dockerfile_does_not_hardcode_target_platform_defaults(self) -> None:
        dockerfile = (REPO_ROOT / "deploy" / "Dockerfile").read_text(encoding="utf-8")
        self.assertNotIn("ARG TARGETARCH=amd64", dockerfile)
        self.assertNotIn("ARG TARGETOS=linux", dockerfile)
        self.assertIn("ARG TARGETOS\n", dockerfile.replace("\r\n", "\n"))
        self.assertIn("ARG TARGETARCH\n", dockerfile.replace("\r\n", "\n"))
        self.assertIn("FROM --platform=$BUILDPLATFORM golang:", dockerfile)
        self.assertIn("CGO_ENABLED=0", dockerfile)

    def test_version_matches_between_web_and_backend(self) -> None:
        version = dr.resolve_repo_version(REPO_ROOT)
        self.assertTrue(len(version.split(".")) >= 3)

    def test_workflow_verifies_both_platforms_before_publishing_formal_tags(self) -> None:
        wf = (REPO_ROOT / ".github" / "workflows" / "docker-publish.yml").read_text(encoding="utf-8")
        self.assertIn("push-by-digest=true", wf)
        self.assertIn("provenance: false", wf)
        self.assertIn("sbom: false", wf)
        self.assertIn("verify-candidate", wf)
        self.assertIn("publish-manifest", wf)
        # Ensure verification steps appear before publish-manifest
        self.assertLess(wf.index("verify-candidate"), wf.index("publish-manifest"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
