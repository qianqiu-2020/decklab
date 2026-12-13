# Embedded in preinst. dpkg has not unpacked the new host yet. Inspect bytes
# with Essential tools only, never invoke the previous host or either worker.
(
  set -efu
  export LC_ALL=C PATH=/usr/bin:/bin
  umask 077
  : "${installed_package:?Missing package name}"
  root=${DPKG_ROOT:-}
  source_dir=$root/usr/libexec/decklab/titanx
  destination=$root/var/lib/decklab-titanx-runtime
  inventory=$root/usr/share/doc/decklab/titanx-components.json
  uid=$(id -u)
  gid=$(id -g)
  fail() {
    echo "DeckLab cannot preserve the installed TitanX worker: $*" >&2
    exit 1
  }
  # Reject redirected paths, files owned by someone else and write access
  # for anyone outside the effective group of the package manager.
  owned() {
    path=$2
    if [ -L "$path" ] || { [ "$1" = -d ] && [ ! -d "$path" ]; } ||
       { [ "$1" = -f ] && [ ! -f "$path" ]; }; then
      fail "Untrusted TitanX runtime path: $path"
    fi
    details=$(stat -c '%u %g %a' -- "$path") || fail "Cannot inspect $path"
    mode=${details##* }
    if [ "${details%% *}" != "$uid" ] || [ "$((0$mode & 0002))" != 0 ] ||
       { [ "$((0$mode & 0020))" != 0 ] && [ "${details% *}" != "$uid $gid" ]; }; then
      fail "Untrusted TitanX runtime path: $path"
    fi
  }
  for dir in usr usr/libexec usr/libexec/decklab usr/libexec/decklab/titanx var var/lib; do
    owned -d "$root/$dir"
  done
  for dir in usr/share usr/share/doc usr/share/doc/decklab; do
    if [ -e "$root/$dir" ] || [ -L "$root/$dir" ]; then owned -d "$root/$dir"; fi
  done
  # Only the two literal names and lower-case hex digests occur in the
  # generated JSON. Accept either order, but no duplicates, escapes or extras.
  if [ -e "$inventory" ] || [ -L "$inventory" ]; then
    owned -f "$inventory"
    [ "$(stat -c %s -- "$inventory")" -le 65536 ] || fail 'Oversized TitanX inventory'
    sums=$(awk '
      { text = text $0 "\n" }
      END {
        if (!sub(/^[ \t\r\n]*[{]/, "", text)) exit 1
        for (i = 1; i <= 2; i++) {
          if (!match(text, /^[ \t\r\n]*"(edge|case-cli)"[ \t\r\n]*:[ \t\r\n]*"[0-9a-f]+"/)) exit 1
          split(substr(text, 1, RLENGTH), pair, "\"")
          if (pair[2] in hash || length(pair[4]) != 64) exit 1
          hash[pair[2]] = pair[4]
          text = substr(text, RLENGTH+1)
          if (i == 1 && !sub(/^[ \t\r\n]*,/, "", text)) exit 1
        }
        if (text !~ /^[ \t\r\n]*[}][ \t\r\n]*$/) exit 1
        print hash["edge"], hash["case-cli"]
      }' < "$inventory") || fail 'Invalid previous TitanX package manifest'
    algorithm=sha256sum
  else
    # Debian may omit /usr/share/doc. Fall back to dpkg metadata only when
    # the SHA-256 manifest is absent, never when it is malformed.
    records=$(dpkg-query --control-show "$installed_package" md5sums) || fail 'Missing previous package checksums'
    sums=$(printf '%s\n' "$records" | awk '
      $2 == "usr/libexec/decklab/titanx/edge" || $2 == "usr/libexec/decklab/titanx/case-cli" {
        if (NF != 2 || length($1) != 32 || $1 !~ /^[0-9a-f]+$/ || $2 in hash) invalid = 1
        hash[$2] = $1
      }
      END {
        edge = hash["usr/libexec/decklab/titanx/edge"]
        cli = hash["usr/libexec/decklab/titanx/case-cli"]
        if (invalid || !edge || !cli) exit 1
        print edge, cli
      }') || fail 'Invalid previous TitanX package checksums'
    algorithm=md5sum
  fi
  set -- "${sums% *}" "${sums#* }"
  if [ -e "$destination" ] || [ -L "$destination" ]; then
    owned -d "$destination"
    stage=
  else
    stage=$(mktemp -d -- "$root/var/lib/.decklab-titanx-XXXXXXXX")
    trap 'rm -f -- "$stage/edge" "$stage/case-cli"; rmdir -- "$stage"' EXIT
    trap 'exit 1' HUP INT TERM
  fi
  for name in edge case-cli; do
    file=$source_dir/$name
    owned -f "$file"
    size=$(stat -c %s -- "$file")
    if [ "$size" -eq 0 ] || [ "$size" -gt 536870912 ]; then fail "Invalid TitanX file size: $name"; fi
    if [ -n "$stage" ]; then
      cat "$file" > "$stage/$name"
      file=$stage/$name
    fi
    sum=$("$algorithm" < "$file")
    [ "${sum%% *}" = "$1" ] || fail "Installed TitanX file differs from its package manifest: $name"
    if [ -z "$stage" ]; then
      owned -f "$destination/$name"
      old=$(sha256sum < "$destination/$name")
      verified=$(sha256sum < "$file")
      [ "$old" = "$verified" ] || fail "Retained TitanX file differs from its package manifest: $name"
    fi
    shift
  done
  if [ -n "$stage" ]; then
    chmod 755 "$stage/edge" "$stage/case-cli" "$stage"
    mv -Tn -- "$stage" "$destination"
    [ ! -e "$stage" ] || fail 'TitanX retention destination changed during upgrade'
    trap - EXIT HUP INT TERM
  fi
)
