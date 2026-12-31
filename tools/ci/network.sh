# Source from the job shell. Parse data, never source project variable contents.
if [ -n "${DECKLAB_CI_NETWORK:-}" ]; then
  while IFS= read -r entry; do
    case "$entry" in
      HTTPS_PROXY=*|NO_PROXY=*|npm_config_registry=*|DECKLAB_INTERNAL_BASE=*|GOPROXY=*)
        export "$entry" ;;
      '') ;;
      *) echo 'Check DECKLAB_CI_NETWORK. Use one supported NAME=value per line.' >&2; return 1 ;;
    esac
  done <<EOF
$DECKLAB_CI_NETWORK
EOF
  unset entry DECKLAB_CI_NETWORK
fi
if [ -n "${CI_SERVER_TLS_CA_FILE:-}" ]; then
  export NODE_EXTRA_CA_CERTS="$CI_SERVER_TLS_CA_FILE" SSL_CERT_FILE="$CI_SERVER_TLS_CA_FILE"
fi
if [ -n "${HTTPS_PROXY:-}" ]; then
  export https_proxy="$HTTPS_PROXY" http_proxy="$HTTPS_PROXY"
fi
if [ -n "${NO_PROXY:-}" ]; then export no_proxy="$NO_PROXY"; fi
