#!/bin/sh
exec </dev/null 2>/dev/null
MAX_BYTES=2048

unavailable() {
    printf '%s\n' 'Weft: pending operator decisions unavailable.'
    exit 0
}

lookup() {
    set -- decisions list --view requests --state pending --summary
    if [ -n "$WEFT_PROJECT_ID" ]; then
        set -- "$@" --project-id "$WEFT_PROJECT_ID"
    fi
    # Where job control is available, include subprocesses holding stdout.
    set -m
    weft "$@" &
    request=$!
    case $- in *m*) group=$request ;; *) group= ;; esac
    set +m
    (
        # A trapped signal interrupts wait. Reap the timer on early success.
        cancelled=
        trap 'cancelled=yes' TERM
        kill -0 "$request" || exit 0
        sleep 3 &
        timer=$!
        if [ -z "$cancelled" ]; then
            wait "$timer"
        fi
        if [ -n "$cancelled" ]; then
            kill "$timer"
            wait "$timer"
        else
            if [ -n "$group" ]; then
                kill -KILL -- "-$group" || kill -KILL "$request"
            else
                kill -KILL "$request"
            fi
        fi
    ) >/dev/null &
    watchdog=$!
    wait "$request"
    result=$?
    kill "$watchdog"
    wait "$watchdog"
    return "$result"
}

command -v weft >/dev/null || unavailable
page=$(lookup) || unavailable
case "$page" in
    '') exit 0 ;;
    'Pending operator decisions ('*) ;;
    *) unavailable ;;
esac

# Count bytes including the final newline. Keep UTF-8 lines intact.
LC_ALL=C
if [ "${#page}" -lt "$MAX_BYTES" ]; then
    printf '%s\n' "$page"
else
    remaining=$((MAX_BYTES - 4))
    while IFS= read -r line; do
        remaining=$((remaining - ${#line} - 1))
        [ "$remaining" -ge 0 ] || break
        printf '%s\n' "$line"
    done <<PAGE
$page
PAGE
    printf '...\n'
fi
exit 0
