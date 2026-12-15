#!/usr/bin/env bash
# Richtet die TeamSpeak-Bridge auf dem Pi ein. Läuft als pi-admin (ohne sudo), NACH dem rsync und
# `docker compose build teamspeak-bridge`. Einmalig; bricht ab, wenn schon eine Config da ist.
#
# Legt an: Datenbank und Rolle teamspeak in matrix-postgres, /opt/data/matrix/teamspeak/{config,registration}.yaml
# (gehört UID 1337), /data/appservices/teamspeak.yaml bei Synapse plus Eintrag in homeserver.yaml.
# Den Query-Login fragt danach set-query-login.sh ab (verdeckt); hier steht kein Passwort.
# Geheimnisse (DB-Passwort, Double-Puppet-Token) fließen nur von Datei zu Datei und werden nie ausgegeben.
set -euo pipefail

TS_ADDRESS=${TS_ADDRESS:-klnmrvn.de:10022}
MATRIX_USER=${MATRIX_USER:-@denny:family-price.de}
IMAGE=local/teamspeak-bridge:0.1.0

[[ $(id -u) -eq 1001 ]] || { echo "Bitte als pi-admin ausführen (ohne sudo)." >&2; exit 1; }
docker image inspect "$IMAGE" >/dev/null || { echo "$IMAGE fehlt: erst docker compose build teamspeak-bridge" >&2; exit 1; }
if docker run --rm -v /opt/data/matrix:/m:ro alpine:latest test -e /m/teamspeak/config.yaml; then
  echo "/opt/data/matrix/teamspeak/config.yaml gibt es schon, nichts geändert." >&2
  exit 1
fi

W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
chmod 700 "$W"

echo "== Beispiel-Config erzeugen"
docker run --rm --user "$(id -u)" -v "$W":/data "$IMAGE" -c /data/config.yaml -e >/dev/null

echo "== Geheimnisse zusammentragen"
DBPW=$(head -c 24 /dev/urandom | base64 | tr -d '/+=' | head -c 32)
docker run --rm -v /opt/data/matrix/matrimail:/d:ro alpine:latest cat /d/config.yaml > "$W/matrimail.yaml"
printf '%s' "$DBPW" > "$W/db.pw"

echo "== Config anpassen"
python3 - "$W" "$TS_ADDRESS" "$MATRIX_USER" <<'PY'
import sys, yaml, pathlib
w = pathlib.Path(sys.argv[1])
cfg = yaml.safe_load((w / "config.yaml").read_text())
mm = yaml.safe_load((w / "matrimail.yaml").read_text())
pw = (w / "db.pw").read_text().strip()

cfg["homeserver"]["address"] = "http://synapse:8008"
cfg["homeserver"]["domain"] = "family-price.de"
a = cfg["appservice"]
a["address"] = "http://teamspeak-bridge:29341"
a["hostname"] = "0.0.0.0"
a["port"] = 29341
a["id"] = "teamspeak"
a["bot"]["username"] = "teamspeakbot"
a["bot"]["displayname"] = "TeamSpeak"
a["username_template"] = "teamspeak_{{.}}"
cfg["matrix"]["federate_rooms"] = False
cfg["database"]["type"] = "postgres"
cfg["database"]["uri"] = f"postgres://teamspeak:{pw}@matrix-postgres/teamspeak?sslmode=disable"
cfg["bridge"]["permissions"] = {"family-price.de": "user", sys.argv[3]: "admin"}
for k in ("allow", "default", "require", "appservice", "allow_key_sharing"):
    if k in mm.get("encryption", {}):
        cfg["encryption"][k] = mm["encryption"][k]
cfg["double_puppet"]["secrets"] = mm["double_puppet"]["secrets"]
cfg["double_puppet"]["allow_discovery"] = False
n = cfg["network"]
n["address"] = sys.argv[2]
n["password_file"] = "/data/query-password"
n["matrix_user"] = sys.argv[3]
(w / "config.yaml").write_text(yaml.safe_dump(cfg, sort_keys=False, allow_unicode=True))
print("  ok (TeamSpeak %s für %s)" % (sys.argv[2], sys.argv[3]))
PY
rm -f "$W/matrimail.yaml"

echo "== Registration erzeugen"
docker run --rm --user "$(id -u)" -v "$W":/data "$IMAGE" -c /data/config.yaml -r /data/registration.yaml -g >/dev/null

echo "== Datenbank teamspeak"
# Passwort über stdin, nicht auf der Kommandozeile (sonst in ps sichtbar). Es ist rein alphanumerisch.
{ printf "\\\\set pw '%s'\n" "$(cat "$W/db.pw")"
  printf '%s\n' "CREATE ROLE teamspeak LOGIN PASSWORD :'pw';" "CREATE DATABASE teamspeak OWNER teamspeak;"
} | docker exec -i matrix-postgres psql -q -U synapse -d postgres -v ON_ERROR_STOP=1
rm -f "$W/db.pw"

echo "== Dateien an ihren Platz"
docker run --rm -v "$W":/w:ro -v /opt/data/matrix:/m alpine:latest sh -euc '
  mkdir -p /m/teamspeak
  cp /w/config.yaml /w/registration.yaml /m/teamspeak/
  chown -R 1337:1337 /m/teamspeak && chmod 700 /m/teamspeak && chmod 600 /m/teamspeak/*.yaml
  cp /w/registration.yaml /m/synapse/appservices/teamspeak.yaml
  chown 991:991 /m/synapse/appservices/teamspeak.yaml && chmod 600 /m/synapse/appservices/teamspeak.yaml
  grep -q "/data/appservices/teamspeak.yaml" /m/synapse/homeserver.yaml || \
    sed -i "s#^  - /data/appservices/steam.yaml\$#&\n  - /data/appservices/teamspeak.yaml#" /m/synapse/homeserver.yaml
  grep -c "/data/appservices/teamspeak.yaml" /m/synapse/homeserver.yaml
'

cat <<'MSG'
Fertig. Nächste Schritte:
  1. docker restart synapse
  2. cd /opt/config && docker compose up -d teamspeak-bridge
  3. Query-Login eintragen: /opt/config/matrix/teamspeak/set-query-login.sh (fragt verdeckt)
MSG
