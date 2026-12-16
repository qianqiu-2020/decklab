# Invoked as the selected account. Only a public key is passed to the board.
set -eu
umask 077
user=$1
action=$2
key=$3
uid=$(id -u)
[ "$(id -un)" = "$user" ] || exit 12
for tool in getent stat flock mktemp grep; do
    command -v "$tool" >/dev/null || exit 13
done
home=$(getent passwd "$user" | cut -d: -f6)
case "$home" in
    /?*) ;;
    *) exit 11 ;;
esac
cd -P "$home" || exit 11
safe() {
    [ ! -L "$1" ] && [ "$(stat -c %u "$1")" = "$uid" ] &&
        [ $((0$(stat -c %a "$1") & 022)) = 0 ]
}
safe . || exit 15
if [ ! -e .ssh ] && [ ! -L .ssh ]; then
    [ "$action" = install ] || exit 0
    mkdir .ssh
fi
[ -d .ssh ] && safe .ssh || exit 15
cd -P .ssh
exec 9<.
flock -x -w 5 9 || exit 15
file=authorized_keys
line="restrict,pty $key decklab"
found=false
original=
stamp() {
    stat -c '%d:%i:%s:%y:%z' "$file"
}
if [ -e "$file" ] || [ -L "$file" ]; then
    [ -f "$file" ] && safe "$file" && [ "$(stat -c %h "$file")" = 1 ] || exit 15
    original=$(stamp)
    if grep -aFqx -- "$line" "$file"; then
        found=true
    else
        [ "$?" = 1 ] || exit 15
    fi
    # Do not replace or remove a grant whose options were edited by its owner.
    if grep -aF -- "${key#* }" "$file" | grep -aFvxq -- "$line"; then exit 14; fi
fi
if [ "$action" = install ]; then
    [ "$found" = false ] || exit 0
elif [ "$action" = remove ]; then
    [ "$found" = true ] || exit 0
else
    exit 15
fi
tmp=$(mktemp .decklab-key.XXXXXXXX)
trap 'rm -f "$tmp"' EXIT
if [ "$action" = install ]; then
    if [ -s "$file" ]; then
        cat "$file" >"$tmp"
        if [ -n "$(tail -c 1 "$file")" ]; then printf '\n' >>"$tmp"; fi
    fi
    printf '%s\n' "$line" >>"$tmp"
else
    grep -aFvx -- "$line" "$file" >"$tmp" || [ "$?" = 1 ]
fi
# Manual edits and other tools need not take our directory lock.
if [ -n "$original" ]; then
    [ "$original" = "$(stamp)" ] || exit 15
else
    [ ! -e "$file" ] && [ ! -L "$file" ] || exit 15
fi
mv -fT "$tmp" "$file"
