#!/usr/bin/env bash
# Render only the systemd heredocs. Never run the network setup commands.
set -eu
cd "${0%/*}/.."
source_file=internal/web/service/hashem.go
failures=0
for iface in gre-a-1 gre-b-1; do
    case "$iface" in
        gre-a-1) marker='foreignSetupBash := fmt.Sprintf' ;;
        gre-b-1) marker='IFNAME="gre-b-1"' ;;
    esac
    template=$(awk -v marker="$marker" '
        index($0, marker) { found=1 }
        found && /cat << .*UNIT_EOF/ {
            sub(/^.*cat << /, "cat << ")
            sub(/ > .*/, "")
            printing=1
        }
        printing { print }
        printing && /^UNIT_EOF$/ { exit }
    ' "$source_file")
    [[ "$template" == 'cat << '* && "$template" == *$'\nUNIT_EOF' ]] || exit 1
    unit=$(IFNAME="$iface" "$BASH" -eu -c "$template")
    if [[ "$unit" == *'$IFNAME'* || "$unit" == *'${IFNAME}'* ||
          "$unit" != *"link add name $iface type gretap"* ||
          "$unit" != *"ExecStop=-/usr/sbin/ip link del $iface"* ]]; then
        echo "FAIL: $iface did not expand correctly" >&2
        failures=1
    else
        echo "PASS: $iface"
    fi
done
exit "$failures"
