# Only the internal installer contains this block. Pin the DER from the
# package itself, never a file fetched by Web or supplied by the service.
install_station_ca() (
  PATH=/usr/sbin:/usr/bin:/sbin:/bin
  export PATH
  pin='@ROOT_SHA256@'
  cert=/usr/lib/decklab/station-root-ca.cer
  anchors=/usr/local/share/ca-certificates
  dest="$anchors/decklab-station-$pin.crt"
  bundle=/etc/ssl/certs/ca-certificates.crt
  [ -f "$cert" ] && [ ! -L "$cert" ] || exit 1
  tmp=$(mktemp -d /tmp/decklab-ca.XXXXXXXX) || exit 1
  trap 'rm -rf "$tmp"' EXIT
  cp "$cert" "$tmp/root.der" || exit 1
  echo "$pin  $tmp/root.der" | sha256sum -c --status || exit 1
  openssl x509 -inform DER -in "$tmp/root.der" -out "$tmp/root.pem" || exit 1
  openssl verify -trusted "$tmp/root.pem" -check_ss_sig "$tmp/root.pem" >/dev/null || exit 1

  # Match the actual certificate, not its subject, filename or issuer.
  trusted_station_ca() {
    awk '
      NR == FNR { if ($0 !~ /^-----/) want = want $0; next }
      /^-----BEGIN CERTIFICATE-----/ { data = ""; next }
      /^-----END CERTIFICATE-----/ { if (data == want) found = 1; next }
      { sub(/\r$/, ""); data = data $0 }
      END { exit !found }
    ' "$tmp/root.pem" "$bundle" &&
      openssl verify -no-CApath -no-CAstore -CAfile "$bundle" "$tmp/root.pem" >/dev/null
  }
  if [ -s "$bundle" ] && trusted_station_ca; then exit 0; fi
  for dir in /usr /usr/local /usr/local/share "$anchors"; do
    [ -n "$(find "$dir" -maxdepth 0 -type d -uid 0 ! -perm /022 -print)" ] || exit 1
  done
  # An earlier run may have been interrupted between copying and rebuilding.
  if [ -e "$dest" ] || [ -L "$dest" ]; then
    [ -f "$dest" ] && [ ! -L "$dest" ] && cmp -s "$tmp/root.pem" "$dest" || exit 1
  else
    install -m 0644 "$tmp/root.pem" "$dest" || exit 1
  fi
  update-ca-certificates || exit 1
  trusted_station_ca || exit 1
)
if ! install_station_ca; then
  echo "decklab: organization HTTPS CA was not confirmed. Check ca-certificates before using the station HTTPS address." >&2
fi
