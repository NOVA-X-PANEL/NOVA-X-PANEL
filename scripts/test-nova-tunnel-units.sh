#!/usr/bin/env bash
# Exercise the rendered Go templates without touching network interfaces.
set -eu
cd "${0%/*}/.."
go test ./internal/web/service -run '^TestTunnel(CarrierRecreate|UnitShell|UnitFoUReuse)$' -count=1 -v
