# TeamSpeak – Matrix-Bridge für den Text-Chat

Go, mautrix-go bridgev2 v0.24.2 (wie die Bridges `zuhause` und `matrimail`). Nur Text, keine Sprache.
Spricht mit dem TeamSpeak-Server über die **SSH-Query** (TS3 ab 3.3 und TS6, Port 10022).

- Bot `@teamspeakbot`, Ghosts `@teamspeak_<uid>`: die TS-UID (Base64 von 20 Bytes) als 40 Hex-Zeichen,
  andere UIDs als `x` + Hex (`pkg/connector/ids.go`, umkehrbar).
- Ein Raum je TS-Kanal (Vorgabe: alle außer Spacern, `network.channels` schränkt ein), ein Raum für
  den Server-Chat, ein Direktchat je TS-Nutzer, der privat schreibt. Private Antworten gehen nur an
  Nutzer, die gerade verbunden sind.
- ServerQuery liest und schreibt Kanal-Chat nur im Kanal, in dem der Query-Client sitzt. Deshalb läuft
  je Kanal eine eigene Verbindung (`network.max_channels`), dazu eine Hauptverbindung für Server-Chat,
  private Nachrichten und Kanal-Änderungen. Alle teilen einen Takt (`command_gap_ms`), bei Fehler 524
  (Flooding) wartet die Bridge und wiederholt.
- **Anmelden** wie bei anderen Netzen über den Login-Weg `query` (Provisioning-API, z. B. „Netze verbinden“
  in der App, oder `login` beim Bot): Server (optional mit `:Port`), Query-Port (leer = 10022; 10011 ist
  die unverschlüsselte Raw-Query und wird abgelehnt), Query-Benutzername, Passwort, optional Sprach-Port
  (leer = 9987), virtuelle Server-ID (hat Vorrang) und Anzeigename. Die Bridge verbindet zur Probe,
  wählt den virtuellen Server und antwortet bei Fehlern mit einem Satz, was zu tun ist. Jede Anmeldung
  ist ein eigener Login (ID `<user>@<host>:<port>/<sprachport>` bzw. `/sid<n>`, gleiche Daten melden neu
  an), die Zugangsdaten stehen nur in den Login-Metadaten der Bridge-DB. Kein stilles Anmelden beim Start;
  ein alter Login `query` aus der Config (`user`, `password_file`) verbindet weiter wie bisher.
- Ausgehend schreibt die Query unter ihrem Nickname (`network.nickname`, je Kanal mit Nummer), deshalb
  steht der Matrix-Name vorn (`Denny: …`). Adressen werden zu `[URL]…[/URL]`, eingehender BBCode zu Text.
- Nachrichten, die der Inhaber des Query-Logins mit seinem eigenen TS-Client schreibt, kommen als seine
  eigenen an (Double Puppet), wenn der Login mit `queryloginadd … cldbid=<eigene DB-ID>` angelegt wurde.
- Der SSH-Schlüssel des Servers wird beim ersten Verbinden je Adresse gemerkt (Login-Metadaten) und danach geprüft;
  bei Abweichung hört die Bridge auf. Fester Wert: `network.host_key`.

## Prüfen

    go build -tags goolm ./... && go vet -tags goolm ./... && go test -tags goolm -count=1 ./...

Gegen einen echten Server (lokal: TS6 in Docker, siehe Kopf von `pkg/tsquery/integration_test.go`):

    TS_ADDR=127.0.0.1:10022 TS_USER=serveradmin TS_PASSWORD_FILE=<datei> go test -tags integration ./pkg/tsquery/

## Server-Seite (TeamSpeak)

- TS6: SSH-Query ist aus. Einschalten mit `TSSERVER_QUERY_SSH_ENABLED=1` (oder `--query-ssh-enable`),
  Port 10022 freigeben (Docker-Mapping, Firewall). TS3: `query_protocols=raw,ssh`.
- Query-Login für eine vorhandene Identität (läuft mit deren Rechten), als Server-Admin:
  `queryloginadd client_login_name=<name> cldbid=<DB-ID>`; das Passwort zeigt der Server einmal.
  Mit dem Recht `b_client_create_modify_serverquery_login` geht es auch selbst per `clientsetserverquerylogin`.
- Die Bridge-IP auf die Query-Allowlist zu setzen (`query_ip_allowlist.txt`), erspart Flood-Sperren.

## Einspielen (Pi)

Build-Ordner `/opt/pi-hole/matrix/teamspeak/` (Kopie dieses Repos ohne `.git`), Dienst `teamspeak-bridge`
in `matrix-compose.yml`. Dann auf dem Pi: `docker compose build teamspeak-bridge`, `setup-on-pi.sh`
(Config, Registration, DB, Appservice), `docker restart synapse`, `docker compose up -d teamspeak-bridge`,
dann in der App bzw. beim Bot anmelden. `set-query-login.sh` (fragt Login und Passwort verdeckt ab) gilt nur
noch für den alten Login `query` aus der Config.

## Knopf „Sprachkanal betreten“

Je gespiegeltem Kanal (und im Server-Chat) setzt die Bridge den Raum-State `com.deltastone.teamspeak.channel`
(state_key leer) mit `url` (`ts3server://<host>?port=<port>&channel=<Pfad>&cid=<id>`), `host`, `port`,
`channel_id`, `channel_path` (Namen vom obersten Kanal, `/` getrennt), `server_name`. Kein Passwort darin.
Host ist `network.voice_host`, sonst der Host der Query-Adresse. Geschrieben wird nur bei Änderung (Portal-Metadaten).
Die Messenger-App zeigt dazu einen Knopf, der den TeamSpeak-Client mit dem Link öffnet.
