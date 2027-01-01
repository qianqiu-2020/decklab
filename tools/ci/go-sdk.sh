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

cached_go_sdk() {
  local archive=$1 hash=$2 url
  [[ -n ${CI_JOB_TOKEN:-} && ${CI_PROJECT_ID:-} =~ ^[0-9]+$ &&
     ${CI_API_V4_URL:-} =~ ^https://[^/]+/api/v4$ ]] || return 1
  url="$CI_API_V4_URL/projects/$CI_PROJECT_ID/packages/generic/decklab-go-sdk/$go_sdk_version/$hash.tar.gz"
  local -a opts=(--proto '=https' -fsS --connect-timeout 5 --max-time 20)
  if [[ -n ${CI_SERVER_TLS_CA_FILE:-} ]]; then opts+=(--cacert "$CI_SERVER_TLS_CA_FILE"); fi
  # A cache miss or damaged copy falls back to the pinned public origin.
  printf 'JOB-TOKEN: %s\n' "$CI_JOB_TOKEN" | curl -H @- "${opts[@]}" -o "$archive" "$url" &&
    printf '%s  %s\n' "$hash" "$archive" | sha256sum -c --status -
}

get_sdk() {
  local url=$1 hash=$2
  local archive="$sdk/${url##*/}"
  if [[ ${url##*/} == "$go_sdk_version.linux-amd64.tar.gz" ]] && cached_go_sdk "$archive" "$hash"; then
    echo 'CI_TIME Go SDK restored from package registry'
  else
    download_sdk "$archive" "$url" "${3:-}"
  fi
  printf '%s  %s\n' "$hash" "$archive" | sha256sum -c -
  tar xf "$archive" -C "$sdk"
}
go_sdk_version=go1.26.12
get_sdk https://mirrors.aliyun.com/golang/"$go_sdk_version".linux-amd64.tar.gz \
  625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f \
  https://mirrors.nju.edu.cn/golang
export PATH="$sdk/go/bin:$PATH"
