#!/usr/bin/env bash
set -euo pipefail

if [[ "$#" != 2 || ( "$1" != amd64 && "$1" != arm64 ) || -z "$2" ]]; then
    echo "用法: bash deploy/build-release.sh <amd64|arm64> <输出目录>" >&2
    exit 2
fi

arch="$1"
repo_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
mkdir -p "$2"
output_dir="$(cd "$2" && pwd)"
work_dir="$(mktemp -d "$output_dir/.jar-ops-release.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
version="$(git -C "$repo_dir" rev-parse --short HEAD 2>/dev/null || echo dev)"

export COPYFILE_DISABLE=1
source_dir="$work_dir/source"
package_name="jar-ops-linux-$arch"
package_dir="$work_dir/$package_name"
mkdir -p "$source_dir" "$package_dir/deploy"
cp "$repo_dir"/go.mod "$repo_dir"/go.sum "$repo_dir"/app.sh "$repo_dir"/*.go "$source_dir/"
tar -C "$repo_dir" --exclude 'web/node_modules' --exclude 'web/dist' --exclude 'internal/web/dist' --exclude '.env*' -cf - internal web |
    tar -C "$source_dir" -xf -
cp "$repo_dir/config.example.yaml" "$package_dir/"
install -m 0755 "$repo_dir/ops.sh" "$package_dir/ops.sh"
cp "$repo_dir/deploy/"{README.md,release.md,service-onboarding.md,logrotate.example.conf} "$package_dir/deploy/"
cp "$repo_dir/web/src/components/ui/LICENSE.shadcn-vue" "$package_dir/deploy/"

(
    cd "$source_dir/web"
    npm ci --no-audit --no-fund
    npm run build
)

(
    cd "$source_dir"
    export GOOS=linux GOARCH="$arch" CGO_ENABLED=0 GOWORK=off
    embedded_files="$(go list -deps -mod=readonly -f '{{if .Module}}{{if .Module.Main}}{{range .EmbedFiles}}{{println .}}{{end}}{{end}}{{end}}' .)"
    if ! grep -E '(^|/)dist/index\.html$' <<< "$embedded_files" >/dev/null; then
        echo "Go 程序尚未嵌入前端首页，无法生成发布包。" >&2
        exit 1
    fi
    if ! grep -Fx 'app.sh' <<< "$embedded_files" >/dev/null; then
        echo "Go 程序尚未嵌入启停脚本，无法生成发布包。" >&2
        exit 1
    fi
    go build -mod=readonly -trimpath -buildvcs=false -ldflags "-X jarops/internal/web.BuildVersion=$version" -o "$package_dir/jar-ops" .
)

archive="$package_name.tar.gz"
tar --no-xattrs --no-acls -C "$work_dir" -czf "$work_dir/$archive" "$package_name"
mv -f "$work_dir/$archive" "$output_dir/$archive"
printf '%s\n' "$output_dir/$archive"
