#!/usr/bin/env bash
# Tests the QRD_FREEZE_WINDOW gate in deploy/vm/deploy.sh.
#
# Everything runs in a temp sandbox: stub docker and curl come first on PATH,
# every QRD_* path points into the sandbox, and the clock is injected with
# QRD_NOW_HHMM. Nothing here touches /opt, the VM or the network.
#
#   bash deploy/vm/tests/freeze-window-test.sh
#   DEPLOY=/path/to/other/deploy.sh bash deploy/vm/tests/freeze-window-test.sh
#   BASE_SCRIPT=/path/to/base/deploy.sh ...   also diff base vs new with the window unset
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY="${DEPLOY:-$HERE/../deploy.sh}"

SB="$(mktemp -d)"
trap 'rm -rf "$SB"' EXIT
PASS=0 FAIL=0
pass() { PASS=$((PASS+1)); printf '   PASS %s\n' "$*"; }
fail() { FAIL=$((FAIL+1)); printf '   FAIL %s\n' "$*"; }
ok()   { if eval "$2"; then pass "$1"; else fail "$1 [$2]"; printf '%s\n' "$OUT" | sed 's/^/        | /'; fi; }

# --- sandbox ---------------------------------------------------------------
mkdir -p "$SB/bin" "$SB/state"
: > "$SB/.env"; echo x > "$SB/token"
git init -q --bare -b main "$SB/origin.git"
git clone -q "$SB/origin.git" "$SB/repo" 2>/dev/null
git -C "$SB/repo" checkout -q -b main 2>/dev/null || true
git -C "$SB/repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "first"
git -C "$SB/repo" push -q origin main
SHA="$(git -C "$SB/repo" rev-parse HEAD)"
cat > "$SB/bin/docker" <<'STUB'
#!/usr/bin/env bash
if [[ "$1" == inspect ]]; then
    case "$*" in
        *'{{.Config.Image}}'*) echo "ghcr.io/mohith1612/qr-dining:sha-0000000" ;;
        *'{{.Image}}'*)        echo "sha256:0" ;;
    esac
    exit 0
fi
if [[ "$1" == exec ]]; then echo 40; exit 0; fi
echo "$*" >> "$SANDBOX/docker.calls"; exit 1
STUB
cat > "$SB/bin/curl" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$SANDBOX/curl.calls"
case "$*" in *api.telegram.org*) exit 0 ;; *) exit 7 ;; esac
STUB
chmod +x "$SB/bin/docker" "$SB/bin/curl"
export SANDBOX="$SB" PATH="$SB/bin:$PATH"
export QRD_PROJECT_DIR="$SB" QRD_REPO_DIR="$SB/repo" QRD_STATE_DIR="$SB/state" \
       QRD_ENV_FILE="$SB/.env" QRD_TELEGRAM_TOKEN_FILE="$SB/token"
unset QRD_FREEZE_WINDOW QRD_NOW_HHMM

OUT="" RC=0
# run <script> <args...>: capture stdout+stderr in OUT and the exit code in RC
run() { local script="$1"; shift; OUT="$(bash "$script" "$@" 2>&1)"; RC=$?; }
reset() { rm -f "$SB"/state/notified-* "$SB/docker.calls" "$SB/curl.calls"; }
strip() { printf '%s\n' "$1" | sed -E 's/^[0-9TZ:-]+  //'; }
W='11:30-15:00,18:30-23:00'

echo "== unset_unchanged (AC1)"
reset; run "$DEPLOY" --auto --dry-run; A="$OUT"; ARC=$RC
reset; QRD_FREEZE_WINDOW= run "$DEPLOY" --auto --dry-run; B="$OUT"; BRC=$RC
ok "unset reaches CI gate"      '[[ "$A" == *"2/6  CI gate"* ]]'
ok "empty reaches CI gate"      '[[ "$B" == *"2/6  CI gate"* ]]'
ok "same exit code"             '[[ $ARC == $BRC ]]'
ok "no freeze text"             '[[ "$A$B" != *"service hours"* && "$A$B" != *reeze* ]]'
ok "unset and empty identical"  '[[ "$(strip "$A")" == "$(strip "$B")" ]]'
if [[ -n "${BASE_SCRIPT:-}" ]]; then
    reset; run "$BASE_SCRIPT" --auto --dry-run
    ok "identical to base script"   '[[ "$(strip "$OUT")" == "$(strip "$A")" && $RC == $ARC ]]'
fi

echo "== in_window_holds (AC2)"
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=12:00 run "$DEPLOY" --auto --dry-run
ok "exit 0"                 '[[ $RC == 0 ]]'
ok "one held line"          '[[ "$(grep -c "held, in service hours" <<<"$OUT")" == 1 ]]'
ok "names the range"        'grep "held, in service hours" <<<"$OUT" | grep -q "11:30-15:00"'
ok "no CI gate"             '[[ "$OUT" != *"CI gate"* ]]'
ok "no docker mutation"     '[[ ! -s "$SB/docker.calls" ]]'

echo "== second_range_holds"
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=20:00 run "$DEPLOY" --auto --dry-run
ok "holds, names 18:30-23:00" '[[ $RC == 0 ]] && grep "held, in service hours" <<<"$OUT" | grep -q "18:30-23:00"'

echo "== notify_once_while_held (AC2)"
reset
QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=12:00 run "$DEPLOY" --auto; R1=$RC
QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=12:00 run "$DEPLOY" --auto; R2=$RC
ok "both runs exit 0"          '[[ $R1 == 0 && $R2 == 0 ]]'
ok "one telegram call in total" '[[ "$(grep -c api.telegram.org "$SB/curl.calls")" == 1 ]]'
ok "second run suppressed"     '[[ "$OUT" == *"report suppressed"* ]]'
ok "no docker mutation"        '[[ ! -s "$SB/docker.calls" ]]'

echo "== outside_proceeds (AC3)"
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=16:00 run "$DEPLOY" --auto --dry-run
ok "reaches CI gate, no held line" '[[ "$OUT" == *"2/6  CI gate"* && "$OUT" != *"held, in service hours"* ]]'

echo "== range_end_releases (AC3)"
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=15:00 run "$DEPLOY" --auto --dry-run
ok "15:00 proceeds"         '[[ "$OUT" == *"2/6  CI gate"* && "$OUT" != *"held, in service hours"* ]]'
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=14:59 run "$DEPLOY" --auto --dry-run
ok "14:59 holds"            '[[ $RC == 0 && "$OUT" == *"held, in service hours"* ]]'
reset; QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=11:30 run "$DEPLOY" --auto --dry-run
ok "11:30 (start) holds"    '[[ "$OUT" == *"held, in service hours"* ]]'
reset; QRD_FREEZE_WINDOW=23:00-24:00 QRD_NOW_HHMM=23:59 run "$DEPLOY" --auto --dry-run
ok "24:00 end accepted, 23:59 holds" '[[ $RC == 0 && "$OUT" == *"held, in service hours"* ]]'

echo "== manual_paths_ignore_window (AC4)"
export QRD_FREEZE_WINDOW=$W QRD_NOW_HHMM=12:00
for args in "--sha $SHA" "--tag x" "--rollback" "--holds" "--clear-hold x" "--status"; do
    reset; run "$DEPLOY" $args --dry-run
    ok "$args: no service-hours text" '[[ "$OUT" != *"service hours"* ]]'
    case "$args" in
        --sha*)     ok "--sha reaches CI gate" '[[ "$OUT" == *"2/6  CI gate"* ]]' ;;
        --holds)    ok "--holds prints no holds" '[[ "$OUT" == *"no holds"* ]]' ;;
        --clear-hold*) ok "--clear-hold prints no hold" '[[ "$OUT" == *"no hold on x"* ]]' ;;
    esac
done
unset QRD_FREEZE_WINDOW QRD_NOW_HHMM

echo "== held_tag_in_window"
reset; HF="$SB/state/hold-sha-${SHA:0:7}"; echo "rolled back" > "$HF"
QRD_FREEZE_WINDOW="$W" QRD_NOW_HHMM=12:00 run "$DEPLOY" --auto --dry-run
ok "held tag in window reports HELD, not service hours" '[[ $RC == 0 && "$OUT" == *"HELD:"* && "$OUT" != *"service hours"* ]]'
rm -f "$HF"

echo "== malformed_* (AC5)"
mal() { # name value [time, default 16:00]
    reset; QRD_FREEZE_WINDOW="$2" QRD_NOW_HHMM="${3:-16:00}" run "$DEPLOY" --auto --dry-run
    ok "malformed_$1 holds and says why" \
       '[[ $RC != 0 && "$OUT" == *"QRD_FREEZE_WINDOW="* && "$OUT" == *malformed* && "$OUT" != *"CI gate"* ]]'
}
mal bad_time        '25:00-26:00'
mal reversed        '15:00-11:30'
mal midnight        '23:00-01:00'
mal trailing_comma  '11:30-15:00,'
mal leading_comma   ',11:30-15:00'
mal double_comma    '11:30-15:00,,18:30-23:00'
mal no_colon        '1130-1500'
mal bad_with_good_in_window '11:30-15:00,99:00-99:30' 12:00
reset; QRD_FREEZE_WINDOW="$W" QRD_NOW_HHMM=ab:cd run "$DEPLOY" --auto --dry-run
ok "malformed injected clock holds" '[[ $RC != 0 && "$OUT" != *"CI gate"* ]]'

echo "== spaces_tolerated"
reset; QRD_FREEZE_WINDOW='11:30-15:00, 18:30-23:00' QRD_NOW_HHMM=20:00 run "$DEPLOY" --auto --dry-run
ok "space after comma holds" '[[ $RC == 0 && "$OUT" == *"held, in service hours"* ]]'

echo
echo "== $PASS passed, $FAIL failed =="
exit $(( FAIL > 0 ))
