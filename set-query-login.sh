#!/usr/bin/env bash
# Trägt den ServerQuery-Login der TeamSpeak-Bridge auf dem Pi ein. Läuft als pi-admin.
# Fragt Adresse der SSH-Query, Login-Namen und Passwort ab (das Passwort verdeckt), schreibt das Passwort
# nach /opt/data/matrix/teamspeak/query-password (Modus 600, UID 1337), Adresse und Namen nach
# network.address/network.user in der Config, dann Neustart der Bridge. Das Passwort steht nie auf der Kommandozeile, im Log oder im Repo.
set -euo pipefail

[[ $(id -u) -eq 1001 ]] || { echo "Bitte als pi-admin ausführen (ohne sudo)." >&2; exit 1; }
read -r -p "Adresse der SSH-Query [klnmrvn.de:10022]: " TS_ADDR
TS_ADDR=${TS_ADDR:-klnmrvn.de:10022}
[[ "$TS_ADDR" =~ ^[A-Za-z0-9.-]+:[0-9]+$ ]] || { echo "Adresse bitte als host:port." >&2; exit 1; }
read -r -p "Query-Login-Name (client_login_name): " TS_USER
[[ -n "$TS_USER" && "$TS_USER" =~ ^[A-Za-z0-9._@-]+$ ]] || { echo "Ungültiger Name." >&2; exit 1; }
read -r -s -p "Query-Passwort: " TS_PW; echo
[[ -n "$TS_PW" ]] || { echo "Kein Passwort." >&2; exit 1; }

W=$(mktemp -d)
trap 'rm -rf "$W"; unset TS_PW' EXIT
chmod 700 "$W"
printf '%s\n' "$TS_PW" > "$W/pw"
unset TS_PW

docker run --rm -v /opt/data/matrix/teamspeak:/d:ro alpine:latest cat /d/config.yaml > "$W/config.yaml"
python3 - "$W/config.yaml" "$TS_USER" "$TS_ADDR" <<'PY2'
import sys, yaml
p, user, addr = sys.argv[1], sys.argv[2], sys.argv[3]
cfg = yaml.safe_load(open(p))
cfg["network"]["user"] = user
cfg["network"]["address"] = addr
print("  network.address =", addr)
open(p, "w").write(yaml.safe_dump(cfg, sort_keys=False, allow_unicode=True))
print("  network.user =", user)
PY2
docker run --rm -v "$W":/w:ro -v /opt/data/matrix/teamspeak:/d alpine:latest sh -euc '
  cp /w/pw /d/query-password
  cp /w/config.yaml /d/config.yaml
  chown 1337:1337 /d/query-password /d/config.yaml && chmod 600 /d/query-password /d/config.yaml
'
cd /opt/config && docker compose restart teamspeak-bridge
echo "Eingetragen. Log: docker logs --since 2m teamspeak-bridge 2>&1 | grep -i -E \"teamspeak|error|warn\""
