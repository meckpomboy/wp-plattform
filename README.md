# WP-Plattform

Schlankes, selbst gehostetes Panel zur Verwaltung von WordPress- und WooCommerce-Sites auf **einem** Ubuntu-Server. Bedienungsvorbild ist Plesk, die Leitlinien sind: benutzerfreundlich, zuverlässig, sicher, wenig bewegliche Teile.

> **Status: in Entwicklung, noch nicht für den Produktivbetrieb.** Sites, Backups und Wiederherstellung werden auf einem Test-VPS erprobt.

## Stand

Vorhanden:

- Anmeldung mit Passwort und TOTP (2FA), Sitzungen, CSRF-Schutz, Begrenzung der Anmeldeversuche
- Verschlüsselte Ablage von Geheimnissen in SQLite (AES-256-GCM)
- Aufgaben-System mit Warteschlange, Live-Protokoll und täglicher Panel-Wartung
- WordPress-Sites anlegen und löschen (eigener Container, Netz und Datenbank je Site, HTTPS über Caddy)
- Tägliche und manuelle Backups mit restic, Wiederherstellung per Klick
- Plugins, Themes und Kern pro Site verwalten, mit Backup vor und Prüfung nach jedem Update
- WordPress-Benutzer anlegen, ändern und löschen
- Paket-Bibliothek (eigene ZIPs und Suche bei wordpress.org) und Vorlagen für neue Sites
- Staging mit Passwortschutz; Live-Schalten wahlweise nur Dateien oder alles
- Geschützte Testkopie auf beliebiger Domain
- Lücken-Prüfung (Wordfence Intelligence), Härtungsstatus und gesperrte Adressen
- Datenbank je Site: SQL-Dump und Adminer unter eigener Adresse
- Einstellungen: Zertifikats-Mail, Backup-Zeit und Aufbewahrung, Passwort und 2FA, Panel-Benutzer
- SSL-Übersicht mit Ablaufwarnung, erneutem Anfordern und eigenen Zertifikaten
- Seite „Updates“ über alle Sites, Sperre gegen Passwort-Raten an `wp-login.php` (fail2ban)

In Arbeit:

- Installationsskript `deploy/install.sh` für Ubuntu 24.04 (wird auf einem Test-VPS erprobt)

Offen: Abnahme einschließlich Neuaufbau aus dem Backup. Reihenfolge und Abnahmekriterien stehen in [PROJEKT.md](PROJEKT.md).

## Technik

Go als einzelnes Binary (ohne CGO), SQLite, serverseitiges HTML ohne Node und CDN. Auf dem Server dazu Docker, Caddy, MariaDB und restic.

## Lokal ausprobieren

Voraussetzung ist Go in der in `go.mod` genannten Version. Der Entwicklungsmodus braucht kein Docker und legt seine Daten in `.wpp-dev/` ab. Authentifizierung und CSRF-Schutz bleiben auch hier aktiv.

PowerShell:

```powershell
$env:WPP_DEV = "1"
go run ./cmd/wpp user add admin   # Passwort setzen, TOTP-Schlüssel in die Authenticator-App übernehmen
go run ./cmd/wpp serve
```

Linux und macOS:

```bash
export WPP_DEV=1
go run ./cmd/wpp user add admin
go run ./cmd/wpp serve
```

Das Panel läuft dann unter <http://127.0.0.1:8090>.

## Entwickeln

```bash
go build ./cmd/wpp
go test ./...
go vet ./...
gofmt -l .
```

## Dokumente

- [PROJEKT.md](PROJEKT.md): verbindliche Spezifikation mit Architektur und Sicherheitsmodell
- [docs/entwurf.html](docs/entwurf.html): klickbarer UI-Entwurf mit Beispieldaten (herunterladen und im Browser öffnen)
