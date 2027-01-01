# Source after installing curl and the CA bundle. Use a private, disposable directory.
sdk=$(mktemp -d)
trap 'rm -rf -- "$sdk"' EXIT
download_sdk() {
  local file=$1 url=$2 backup=$3
  local -a opts=(--proto '=https' --proto-redir '=https' -fsSL --connect-timeout 15 --max-time 180)
  if [[ -n $backup ]]; then
    # Fail over on transfer errors only. A hash mismatch must stop the build.
    curl "${opts[@]}" -o "$file" "$url" && return 0
    url="$backup/${url##*/}"
    printf 'Retrying SDK download from %s\n' "$url" >&2
  fi
  curl "${opts[@]}" --retry 2 --retry-all-errors --retry-max-time 300 -o "$file" "$url"
}

get_sdk() {
  local url=$1 hash=$2
  local archive="$sdk/${url##*/}"
  download_sdk "$archive" "$url" "${3:-}"
  printf '%s  %s\n' "$hash" "$archive" | sha256sum -c -
  tar xf "$archive" -C "$sdk"
}
get_sdk https://mirrors.aliyun.com/golang/go1.26.12.linux-amd64.tar.gz \
  625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f \
  https://mirrors.nju.edu.cn/golang
export PATH="$sdk/go/bin:$PATH"
