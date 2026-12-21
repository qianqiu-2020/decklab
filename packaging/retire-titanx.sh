# Earlier packages enabled a second .path unit. Remove its recorded link
# even in an offline image. Neither helper runs the worker or owns a board.
if [ -d /run/systemd/system ]; then
  for old_unit in decklab-titanx.path decklab-titanx-enroll.service; do
    case "$(systemctl show --property=ActiveState --value "$old_unit" 2>/dev/null || true)" in
      active|activating|reloading) deb-systemd-invoke stop "$old_unit" ;;
    esac
  done
fi
deb-systemd-helper purge decklab-titanx.path >/dev/null
