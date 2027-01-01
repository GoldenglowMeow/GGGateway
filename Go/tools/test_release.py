"""Check the exact Compose files shipped in a release, without a Docker daemon."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import release


class DeploymentFilesTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.files = release.deployment_files("DemoOwner/Gateway", self.root)

    def config(self, filename, **env):
        return subprocess.run(
            ["docker", "compose", "--env-file", "/dev/null", "-p", "ggg-release-test",
             "-f", str(self.root / filename), "config", "--format", "json"],
            env={**{k: v for k, v in os.environ.items() if not k.startswith(("GG_", "COMPOSE_"))}, **env},
            capture_output=True, text=True, timeout=30)

    def test_single_shell_installer_and_manager(self):
        manager = self.root / "ggg"
        self.assertIn(manager, self.files)
        self.assertTrue(os.access(manager, os.X_OK))
        lines = manager.read_text().splitlines()
        self.assertEqual(lines[0], "#!/bin/sh")
        self.assertIn("REPO=DemoOwner/Gateway", lines)
        subprocess.run(["sh", "-n", str(manager)], check=True)
        subprocess.run([str(manager), "--help"], check=True, capture_output=True)

    def test_require_address_and_password_only_for_nas(self):
        base = json.loads(self.config("compose.yaml").stdout)
        self.assertEqual(base["services"]["gggateway"]["ports"][0]["host_ip"], "127.0.0.1")
        for missing, env in (("GG_BIND", {"GG_ADMIN_KEY": "example for test"}),
                             ("GG_ADMIN_KEY", {"GG_BIND": "192.168.31.20", "GG_ADMIN_KEY": ""})):
            result = self.config("compose.nas.yaml", **env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(missing, result.stderr)

    def test_nas_mounts_and_images(self):
        self.assertIn(self.root / "compose.nas.yaml", self.files)
        values = dict(GG_BIND="192.168.31.20", GG_ADMIN_KEY="example for test", GG_PORT="28080")
        for path in ("", "/volume1/docker/gggateway/data"):
            values["GG_DATA_DIR"] = path
            cfg = json.loads(self.config("compose.nas.yaml", **values).stdout)
            self.assertEqual(cfg, json.loads(self.config("compose.yaml", **values).stdout))
            services = cfg["services"]
            gateway = services["gggateway"]
            self.assertEqual(gateway["ports"][0]["host_ip"], values["GG_BIND"])
            self.assertEqual(gateway["ports"][0]["published"], "28080")
            self.assertEqual(gateway["environment"]["GG_ADMIN_KEY"], values["GG_ADMIN_KEY"])
            data = next(m for m in gateway["volumes"] if m["target"] == "/data")
            self.assertEqual(data["source"], path or "gateway-data")
            self.assertEqual(data["type"], "bind" if path else "volume")
            self.assertEqual(services["renderer"]["network_mode"], "none")
            self.assertEqual([v["target"] for v in services["renderer"]["volumes"]], ["/ipc"])
            for name, suffix in (("gggateway", ""), ("renderer", "-renderer")):
                self.assertEqual(services[name]["image"], f"ghcr.io/demoowner/gateway{suffix}:{release.version_number()}")


if __name__ == "__main__":
    unittest.main()
