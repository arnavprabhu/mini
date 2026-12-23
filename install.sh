#!/bin/sh
# Install mini on macOS and Linux.
# Environment: MINI_VERSION, MINI_INSTALL_DIR, MINI_DOWNLOAD_URL, MINI_NO_MODIFY_PATH,
#              MINI_FROM_SOURCE, MINI_REPO_URL.
set -eu

repo=arnavprabhu/mini
repo_url=${MINI_REPO_URL:-https://github.com/arnavprabhu/mini.git}
download_url=${MINI_DOWNLOAD_URL:-https://github.com/arnavprabhu/mini/releases}
version=${MINI_VERSION:-}
no_modify_path=${MINI_NO_MODIFY_PATH:-}
from_source=${MINI_FROM_SOURCE:-}
home=${HOME:-}

for arg in "$@"; do
	case $arg in
	--from-source) from_source=1 ;;
	esac
done

err() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '%s\n' "$*"
}

[ -n "$home" ] || err "HOME is not set"

# The platform decides the asset name.
os=$(uname -s)
case $os in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) err "unsupported operating system: $os (on Windows use install.ps1)" ;;
esac

arch=$(uname -m)
case $arch in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) err "unsupported architecture: $arch" ;;
esac

# Under Rosetta, uname reports x86_64 on an Apple Silicon Mac; the native
# binary is the one to install.
if [ "$os" = darwin ] && [ "$arch" = amd64 ]; then
	if [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
		arch=arm64
	fi
fi

asset=mini-$os-$arch

# Settings.
if [ -n "${MINI_INSTALL_DIR:-}" ]; then
	install_dir=$MINI_INSTALL_DIR
else
	install_dir=$home/.local/bin
fi
# A trailing slash would keep the directory from matching its PATH entry.
while [ "$install_dir" != "/" ] && [ "${install_dir%/}" != "$install_dir" ]; do
	install_dir=${install_dir%/}
done
download_url=${download_url%/}
if [ -n "$version" ]; then
	base=$download_url/download/$version
else
	base=$download_url/latest/download
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/mini-install.XXXXXX")
new=
path_tmp=
cleanup() {
	rm -rf "$tmp"
	if [ -n "$new" ]; then
		rm -f "$new"
	fi
	if [ -n "$path_tmp" ]; then
		rm -f "$path_tmp"
	fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

# find_blood locates the blood compiler (in PATH or ~/.blood/bin).
find_blood() {
	if command -v blood >/dev/null 2>&1; then
		command -v blood
		return 0
	fi
	if [ -x "$home/.blood/bin/blood" ]; then
		printf '%s\n' "$home/.blood/bin/blood"
		return 0
	fi
	return 1
}

# build_from_source clones the repo (or uses a local path in MINI_REPO_URL) and
# compiles mini with the Blood toolchain.
build_from_source() {
	blood_bin=$(find_blood) || err "Blood compiler not found.
Install Blood first:
  curl -fsSLO https://github.com/anomalyco/blood/raw/HEAD/tools/install/install.sh && sh install.sh
Then re-run with MINI_FROM_SOURCE=1."

	command -v git >/dev/null 2>&1 || err "git is required when building from source (MINI_FROM_SOURCE=1)"

	src_dir=$tmp/src
	note "building mini from source with $($blood_bin --version)..."
	if [ -n "$version" ]; then
		git clone --depth 1 --branch "$version" "$repo_url" "$src_dir"
	else
		git clone --depth 1 "$repo_url" "$src_dir"
	fi
	(
		cd "$src_dir"
		"$blood_bin" pkg fetch
		"$blood_bin" build -o "$tmp/$asset"
	)
	if command -v strip >/dev/null 2>&1; then
		strip "$tmp/$asset" 2>/dev/null || true
	fi
}

# fetch downloads one release file into $tmp, from the release URL or, when
# that fails, through the GitHub CLI.
fetch() {
	file=$1
	url=$base/$file
	if command -v curl >/dev/null 2>&1; then
		if curl -fsSL -o "$tmp/$file" "$url"; then
			return 0
		fi
	elif command -v wget >/dev/null 2>&1; then
		if wget -q -O "$tmp/$file" "$url"; then
			return 0
		fi
	fi
	rm -f "$tmp/$file"
	if command -v gh >/dev/null 2>&1; then
		if [ -n "$version" ]; then
			if gh release download "$version" --repo "$repo" --pattern "$file" --dir "$tmp"; then
				return 0
			fi
		else
			if gh release download --repo "$repo" --pattern "$file" --dir "$tmp"; then
				return 0
			fi
		fi
	fi
	err "download failed: $url
Check your network connection and the URL, or build from source with Blood (MINI_FROM_SOURCE=1)."
}

if [ "$from_source" = 1 ]; then
	build_from_source
else
	fetch "$asset"
	fetch checksums.txt

	# Verify the SHA-256 against checksums.txt before anything is installed.
	sum=$(tr -d '\r' <"$tmp/checksums.txt" | awk -v f="$asset" '$2 == f { print $1; exit }')
	[ -n "$sum" ] || err "checksums.txt has no line for $asset"
	if command -v sha256sum >/dev/null 2>&1; then
		actual=$(sha256sum "$tmp/$asset" | awk '{ print $1 }')
	elif command -v shasum >/dev/null 2>&1; then
		actual=$(shasum -a 256 "$tmp/$asset" | awk '{ print $1 }')
	else
		err "need sha256sum or shasum to verify the download"
	fi
	if [ "$(printf %s "$sum" | tr 'A-F' 'a-f')" != "$(printf %s "$actual" | tr 'A-F' 'a-f')" ]; then
		err "checksum mismatch for $asset: expected $sum, got $actual"
	fi
fi

# Write next to the old binary and rename over it, so replacing a running
# mini is safe.
mkdir -p "$install_dir"
new=$install_dir/.mini.$$.tmp
cp "$tmp/$asset" "$new"
chmod 755 "$new"
mv -f "$new" "$install_dir/mini"
new=

path_has_dir() {
	dir=$1
	old_ifs=$IFS
	IFS=:
	for entry in $PATH; do
		if [ "$entry" = "$dir" ]; then
			IFS=$old_ifs
			return 0
		fi
	done
	IFS=$old_ifs
	return 1
}

single_quote() {
	printf "'"
	printf '%s' "$1" | sed "s/'/'\\\\''/g"
	printf "'"
}

# fish_escape quotes a word for fish by backslash-escaping what is not safe.
fish_escape() {
	printf '%s' "$1" | sed 's|[^A-Za-z0-9_@%+=:,./~-]|\\&|g'
}

changed=
already=
# add_line makes the given line the one line of file that ends with the
# "# mini" marker: it appends it when there is none, replaces a different one
# and does nothing when it is already exactly there.
add_line() {
	file=$1
	line=$2
	mkdir -p "$(dirname "$file")"
	if [ -f "$file" ] && grep -q '# mini$' "$file"; then
		if grep -qxF -e "$line" "$file"; then
			message="PATH is already set in $file; open a new terminal for it to take effect"
			if [ -n "$already" ]; then
				already="$already
$message"
			else
				already=$message
			fi
			return 0
		fi
		# Rewrite through a temporary file in the same directory, so the file
		# keeps its mode. A symbolic link is written through, not replaced.
		path_tmp=$file.mini.$$
		rm -f "$path_tmp"
		cp -p "$file" "$path_tmp"
		MINI_LINE=$line awk '
			/# mini$/ {
				if (!done) { print ENVIRON["MINI_LINE"]; done = 1 }
				next
			}
			{ print }
		' "$file" >"$path_tmp"
		if [ -L "$file" ]; then
			cat "$path_tmp" >"$file"
			rm -f "$path_tmp"
		else
			mv -f "$path_tmp" "$file"
		fi
		path_tmp=
	else
		if [ -s "$file" ] && [ -n "$(tail -c 1 "$file")" ]; then
			printf '\n' >>"$file"
		fi
		printf '%s\n' "$line" >>"$file"
	fi
	changed="$changed
  $file"
}

if ! path_has_dir "$install_dir" && [ "$no_modify_path" != 1 ]; then
	shell_name=$(basename "${SHELL:-sh}")
	path_line="export PATH=$(single_quote "$install_dir"):\"\$PATH\" # mini"
	case $shell_name in
	zsh) add_line "${ZDOTDIR:-$home}/.zshrc" "$path_line" ;;
	bash)
		add_line "$home/.bashrc" "$path_line"
		if [ "$os" = darwin ]; then
			add_line "$home/.bash_profile" "$path_line"
		fi
		;;
	fish) add_line "$home/.config/fish/config.fish" "set -gx PATH $(fish_escape "$install_dir") \$PATH # mini" ;;
	*) add_line "$home/.profile" "$path_line" ;;
	esac
fi

version_line=$("$install_dir/mini" -version 2>/dev/null || true)
if [ -n "$version_line" ]; then
	note "$version_line"
fi
note "installed to $install_dir/mini"
if [ -n "$changed" ]; then
	printf 'updated PATH in:%s\n' "$changed"
	note "open a new terminal for PATH to take effect"
fi
if [ -n "$already" ]; then
	printf '%s\n' "$already"
fi
if [ "$no_modify_path" = 1 ] && ! path_has_dir "$install_dir"; then
	note "PATH was not modified (MINI_NO_MODIFY_PATH=1); add $install_dir to PATH yourself"
fi
