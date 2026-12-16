# Only packages shipping Edge include this block in their configure step.
# Compare the running image, even on reinstall. dpkg may already have replaced
# its directory entry on a previous upgrade while the old process kept working.
(
  worker=decklab-titanx.service
  apply=decklab-titanx-boards.service
  edge=/usr/libexec/decklab/titanx/edge
  retained=/var/lib/decklab-titanx-runtime/edge
  systemctl is-active --quiet "$worker" || exit 0
  pid=$(systemctl show --property=MainPID --value "$worker") || pid=
  case "$pid" in
    ''|0*|1|*[!0-9]*) echo "decklab: cannot identify running TitanX Edge, leaving it unchanged" >&2; exit 0 ;;
  esac
  running=/proc/$pid/exe
  case "$(readlink "$running")" in
    "$edge"|"$edge (deleted)"|"$retained"|"$retained (deleted)") ;;
    *) echo "decklab: unrecognized TitanX process, leaving it unchanged" >&2; exit 0 ;;
  esac
  if cmp -s "$edge" "$running"; then
    echo "decklab: TitanX Edge kept running (code unchanged)"
    exit 0
  elif [ "$?" != 1 ]; then
    echo "decklab: cannot compare TitanX Edge binaries, leaving it unchanged" >&2
    exit 0
  fi

  # The existing one-shot can wait indefinitely. Respect service policy for
  # both operations, but never hold the dpkg lock while waiting for boards.
  if [ -x /usr/sbin/policy-rc.d ]; then
    for unit in "$apply" "$worker"; do
      action=start
      if [ "$unit" = "$worker" ]; then action=restart; fi
      policy=0
      /usr/sbin/policy-rc.d "$unit" "$action" >/dev/null || policy=$?
      case "$policy" in
        0|104) ;;
        *) echo "decklab: TitanX Edge update deferred by policy-rc.d ($policy)" >&2; exit 0 ;;
      esac
    done
  fi
  if ! systemctl is-active --quiet "$worker" ||
     [ "$(systemctl show --property=MainPID --value "$worker")" != "$pid" ]; then
    echo "decklab: TitanX process changed during upgrade, skipping refresh"
    exit 0
  fi
  if ! systemctl --no-block --job-mode=fail start "$apply"; then
    echo "decklab: could not queue TitanX Edge update, check $apply" >&2
    exit 1
  fi
  echo "decklab: TitanX Edge changed, queued $apply to restart it when idle"
)
