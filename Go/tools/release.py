"""Build the same standalone binaries locally and in the Go release workflow."""
import argparse
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
TARGETS = {
    "windows-amd64": "GGGateway-Windows-amd64-v{version}.exe",
    "linux-amd64": "GGGateway-Linux-amd64-v{version}",
    "linux-arm64": "GGGateway-Linux-arm64-v{version}",
}


def version_number():
    source = (ROOT / "internal/gateway/version.go").read_text(encoding="utf-8")
    match = re.search(r'^const Version = "([0-9]+\.[0-9]+\.[0-9]+)"$', source, re.M)
    if not match or any(str(int(n)) != n for n in match[1].split(".")):
        raise ValueError("Invalid Go version")
    version = match[1]
    compose = (ROOT / "compose.yaml").read_text(encoding="utf-8")
    if compose.count("$" + "{GG_VERSION:-" + version + "}") != 2:
        raise ValueError("Go version and pinned Compose image versions differ")
    return version


def build(target, version, repo, dest, overlay):
    system, arch = target.split("-")
    flags = "-s -w -X github.com/GoldenglowMeow/GGGateway/Go/internal/gateway.ReleaseRepository=" + repo
    if system == "windows":
        flags += " -H windowsgui"
        if not (ROOT / "cmd/gggateway/resources_windows_amd64.syso").is_file():
            raise ValueError("Missing embedded Windows icon and manifest")
    output = dest / TARGETS[target].format(version=version)
    subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-overlay", str(overlay),
                    "-ldflags", flags, "-o", str(output), "./cmd/gggateway"],
                   env=dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED="0"),
                   cwd=ROOT, check=True)
    return output


def nas_compose(compose):
    """Keep the one-file NAS download in sync with the regular renderer and data mounts."""
    for key, default, prompt in (
        ("GG_BIND", "127.0.0.1", "请填写 NAS 的局域网 IPv4 地址"),
        ("GG_ADMIN_KEY", "", "请设置至少 12 位管理密码"),
    ):
        marker = "${" + key + ":-" + default + "}"
        if compose.count(marker) != 1:
            raise ValueError(f"Missing or ambiguous Compose default for {key}")
        compose = compose.replace(marker, "${" + key + ":?" + prompt + "}")
    return """# NAS 单文件部署，请在项目的环境变量中设置以下两项后再启动。
# GG_BIND 填 NAS 的局域网 IPv4 地址，GG_ADMIN_KEY 填至少 12 位的管理密码。
# GG_PORT 默认为 18080，数据默认保存在项目命名卷中。
""" + compose


def deployment_files(repo, dest):
    files = []
    # The release attachments also work in forks without editing image names.
    for name in ("compose.yaml", "compose.dual.yaml", ".env.example", "ggg"):
        source = (ROOT / name).read_text(encoding="utf-8")
        name = "env.example" if name == ".env.example" else name
        file = dest / name
        if name == "ggg":
            source, count = re.subn(r"^REPO=GoldenglowMeow/GGGateway$", f"REPO={repo}", source, flags=re.M)
            if count != 1:
                raise ValueError("Expected one ggg release repository")
            file.write_bytes(source.encode())
            file.chmod(0o755)
        else:
            file.write_bytes(source.replace("ghcr.io/goldenglowmeow/gggateway",
                                            "ghcr.io/" + repo.lower()).encode())
        files.append(file)
    nas = dest / "compose.nas.yaml"
    nas.write_bytes(nas_compose((dest / "compose.yaml").read_text(encoding="utf-8")).encode())
    files.append(nas)
    return files


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--version", action="store_true")
    parser.add_argument("--tag")
    parser.add_argument("--repo", default="GoldenglowMeow/GGGateway")
    parser.add_argument("--out", type=Path, default=ROOT / "dist")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--target", choices=TARGETS)
    mode.add_argument("--deployment-only", action="store_true")
    args = parser.parse_args()
    version = version_number()
    if args.tag is not None and args.tag != "go-v" + version:
        parser.error(f"Expected tag go-v{version}")
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+", args.repo):
        parser.error("Invalid repository")
    if args.version:
        print(version)
        return
    dest = args.out.resolve()
    dest.mkdir(parents=True, exist_ok=True)
    if args.deployment_only:
        deployment_files(args.repo, dest)
        return
    with tempfile.TemporaryDirectory(prefix="gggateway-web-") as work:
        # Run the generator on the build host, then reuse its output for all targets.
        host = {k: v for k, v in os.environ.items() if k not in ("GOOS", "GOARCH")}
        subprocess.run(["go", "run", "-mod=readonly", "./web/internal/pack", work],
                       env=host, cwd=ROOT, check=True)
        overlay = Path(work) / "overlay.json"
        if args.target:
            print(build(args.target, version, args.repo, dest, overlay))
            return
        files = [build(target, version, args.repo, dest, overlay) for target in TARGETS]
    files.extend(deployment_files(args.repo, dest))
    with (dest / "SHA256SUMS").open("w", encoding="ascii", newline="\n") as hashes:
        for file in files:
            hashes.write(hashlib.sha256(file.read_bytes()).hexdigest() + "  " + file.name + "\n")
    print(f"Go v{version} ready in {dest}")


if __name__ == "__main__":
    main()
