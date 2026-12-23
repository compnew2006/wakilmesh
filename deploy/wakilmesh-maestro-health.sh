#!/usr/bin/env bash
# WakilMesh maestro health watchdog (hook script).
#
# systemd supervises serve while the guest lives, but /etc is
# ephemeral: after VM replacement the unit is gone and nothing
# starts serve. This hook closes that gap: every poll it checks
# the service, reinstalls the unit from the persistent mirror
# (~/.muse-bridge/) when missing, and (re)starts it. Recovery
# is silent; an agent is woken only when recovery fails, at
# most once per 30 minutes. flock prevents overlapping polls
# from racing an install.
set -euo pipefail
source "$HATCH_HOOK_RUNTIME"

SERVICE="wakilmesh-maestro.service"
MIRROR="/home/hatch/.muse-bridge/wakilmesh-maestro.service"
UNIT="/etc/systemd/system/wakilmesh-maestro.service"
REALERT_SECS=1800

exec 9>"/tmp/wakilmesh-maestro-health.lock"
if ! flock -n 9; then
    silent "another health poll is recovering the maestro" '{}'
fi

if systemctl is-active --quiet "$SERVICE" 2>/dev/null; then
    hook_state_set '{}'
    silent "maestro serve active" '{}'
fi

# Recover: reinstall unit if the guest was replaced, then start.
recovered="false"
if [[ -f "$MIRROR" ]]; then
    if [[ ! -f "$UNIT" ]] || ! cmp -s "$MIRROR" "$UNIT"; then
        cp "$MIRROR" "$UNIT" 2>/dev/null || true
        systemctl daemon-reload 2>/dev/null || true
    fi
    systemctl enable "$SERVICE" >/dev/null 2>&1 || true
    systemctl reset-failed "$SERVICE" >/dev/null 2>&1 || true
    systemctl restart "$SERVICE" >/dev/null 2>&1 || true
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        if systemctl is-active --quiet "$SERVICE" 2>/dev/null; then
            recovered="true"
            break
        fi
        sleep 1
    done
fi

if [[ "$recovered" == "true" ]]; then
    hook_state_set '{}'
    silent "maestro serve recovered by watchdog" '{}'
fi

state="$(hook_state_get)"
last_alert="$(printf '%s' "$state" | jq -r '.last_alert_epoch // 0')"
now="$(date +%s)"
if [[ $(( now - last_alert )) -lt "$REALERT_SECS" ]]; then
    silent "maestro serve down, already alerted" '{}'
fi
hook_state_set "$(jq -cn --argjson now "$now" '{last_alert_epoch: $now}')"

status="$(systemctl status "$SERVICE" --no-pager -l 2>&1 | head -20 || true)"
payload="$(jq -cn --arg status "$status" '{service: "wakilmesh-maestro.service", systemctl_status: $status}')"
wake "WakilMesh maestro serve is down and watchdog recovery failed" "$payload"
