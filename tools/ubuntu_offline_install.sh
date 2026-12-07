# Template paired with the generated release filenames and digests.
verify_only=false
import_hermes=false
case "${1-}" in
    --verify-only) verify_only=true ;;
    --import-hermes) import_hermes=true ;;
    '') ;;
    *) echo 'Usage: install.sh [--verify-only | --import-hermes]' >&2; exit 2 ;;
esac
if [ "$#" -gt 1 ]; then
    echo 'Choose one optional argument.' >&2
    exit 2
fi
if [ -n "${complete:-}" ] && $import_hermes; then
    echo 'This installation kit uses the bundled graphical runner.' >&2
    exit 2
fi

. /etc/os-release
if [ "${ID:-}" != ubuntu ] || [ "${VERSION_ID:-}" != 22.04 ] ||
   [ "$(dpkg --print-architecture)" != amd64 ]; then
    echo 'This offline kit requires Ubuntu 22.04 amd64.' >&2
    exit 1
fi
if $verify_only; then exit 0; fi
if [ "$(id -u)" -ne 0 ]; then
    echo 'Run the verified installer with sudo sh.' >&2
    exit 1
fi

# Protect installed station data from a channel change or an implicit downgrade.
for package in decklab decklab-station decklab-desktop decklab-titanx; do
    info="$(dpkg-query -W -f='${db:Status-Status} ${Version} ${DeckLab-Edition}' "$package" 2>/dev/null || true)"
    case "$info" in
        installed\ *)
            installed_version=${info#installed }
            installed_edition=${installed_version#* }
            installed_version=${installed_version%% *}
            if [ "$installed_edition" != "$edition" ] ||
               dpkg --compare-versions "$installed_version" gt "$version"; then
                echo "The installed $package has a different edition or a newer version." >&2
                exit 1
            fi
            ;;
    esac
done

work="$(mktemp -d /tmp/decklab-offline.XXXXXXXX)"
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
chmod 0755 "$work"
tar -xzf "$apt" -C "$work"
mkdir "$work/apt-lists" "$work/packages/partial"
configure_apt
set --
while IFS= read -r dependency; do
    set -- "$@" "$dependency"
done < "$work/package-versions.txt"
apt-get -o Dir::Etc::main=/dev/null -o Dir::Etc::parts=- -o Dir::Etc::preferences=/dev/null \
    -o Dir::Etc::preferencesparts=- -o Dir::Etc::sourcelist="$work/apt.list" -o Dir::Etc::sourceparts=- \
    -o Dir::State::lists="$work/apt-lists" -o Dir::Cache="$work" -o Dir::Cache::archives="$work/packages" \
    --assume-yes --no-install-recommends --no-remove --no-download install "$@"

if [ -n "${complete:-}" ]; then
    dpkg -i "$bundle_dir/$complete"
    exit 0
fi
set -- "$station" "$desktop"
if [ -n "${titanx:-}" ]; then set -- "$@" "$titanx"; fi
dpkg -i "$@"
if $import_hermes; then
    decklab-update --hermes-image "$bundle_dir/$hermes" --sha256 "$hermes_digest"
else
    printf 'To import the Hermes image into the selected Docker engine, run:\n'
    printf '  sudo decklab-update --hermes-image %s --sha256 %s\n' "$hermes" "$hermes_digest"
fi
