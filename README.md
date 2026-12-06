# WP-Plattform

**Selbst gehostetes Panel für WordPress- und WooCommerce-Sites auf einem Ubuntu-Server.**

![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Ubuntu](https://img.shields.io/badge/Ubuntu-24.04-E95420?logo=ubuntu&logoColor=white)
![Status](https://img.shields.io/badge/Status-in%20Entwicklung-orange)

Bedienungsvorbild ist Plesk. Die Leitlinien: benutzerfreundlich, zuverlässig, sicher, wenig bewegliche Teile.

> [!WARNING]
> **Noch nicht für den Produktivbetrieb.** Die Funktionen werden auf einem Test-VPS erprobt. Die Abnahme einschließlich Neuaufbau aus dem Backup steht aus, und ein unabhängiges Sicherheitsreview gab es nicht.

## Funktionen

| Bereich | Was das Panel kann |
|---|---|
| **Sites** | Anlegen und löschen, je Site eigener Container, eigenes Netz und eigene Datenbank, Vorlagen für neue Sites |
| **WordPress** | Plugins, Themes, Kern und Benutzer verwalten, Updates über alle Sites, Backup davor und Prüfaufruf danach |
| **Pakete** | Bibliothek für eigene ZIPs und Suche bei wordpress.org |
| **Staging** | Passwortgeschützte Kopie, live schalten nur Dateien oder alles, Testkopie auf anderer Domain |
| **Backups** | Täglich und auf Knopfdruck mit restic, Wiederherstellung per Klick, einstellbare Aufbewahrung |
| **SSL** | Automatisch über Let's Encrypt, eigene Zertifikate, Übersicht mit Ablaufwarnung |
| **Datenbank** | SQL-Dump und Adminer unter eigener Adresse |
| **Sicherheit** | Lücken-Prüfung (Wordfence Intelligence), Härtung, fail2ban-Anzeige |
| **Panel** | Anmeldung mit 2FA, Benutzerverwaltung, Aufgaben mit Live-Protokoll, Einstellungen |

## Architektur

```mermaid
flowchart LR
    Internet((Internet)) -->|80 / 443| Caddy
    Caddy -->|admin-domain| Panel["Panel (Go)"]
    Caddy -->|db.admin-domain| Proxy["Adminer-Proxy"]
    Caddy -->|site-domain| Site["WordPress-Container<br>je Site"]
    Proxy --> Adminer["Adminer<br>nur bei Bedarf"]
    Panel --> SQLite[(SQLite)]
    Panel -->|steuert| Site
    Site --> MariaDB[(MariaDB)]
    Adminer --> MariaDB
    Panel -->|restic| Storage[(Backup-Ziel)]
```

Das Panel ist ein einziges Go-Binary ohne CGO, mit serverseitigem HTML ohne Node und CDN. Auf dem Server kommen Docker, Caddy, MariaDB und restic dazu.

## Sicherheit

- Panel, Adminer und Site-Ports sind nur auf `127.0.0.1` erreichbar, nach außen geht alles über Caddy.
- Geheimnisse liegen in SQLite nur verschlüsselt (AES-256-GCM).
- CSRF-Token und Origin-Prüfung, Begrenzung der Anmeldeversuche, erneuter TOTP-Code für heikle Aktionen.
- Adminer läuft nie unter der Adresse des Panels.

> [!IMPORTANT]
> Das Panel läuft als Root-Dienst, weil es Docker steuert. Alle Panel-Benutzer sind Administratoren.

## Installation

**Voraussetzungen**

- Frischer Server mit Ubuntu 24.04 und Root-Zugang per SSH
- DNS-Einträge für `<admin-domain>` und `db.<admin-domain>` auf den Server
- Optional für Backups: eine Hetzner Storage Box (SFTP)

```bash
git clone https://github.com/meckpomboy/wp-plattform.git
cd wp-plattform/deploy
sudo ./install.sh              # --acme-staging zum Testen, --harden-ssh nur mit hinterlegtem SSH-Schlüssel
sudo wpp user add <name>       # der TOTP-Schlüssel wird nur einmal angezeigt
```

Das Skript fragt Admin-Domain, E-Mail für Let's Encrypt und optional das Backup-Ziel ab.

> [!CAUTION]
> Bewahre `/etc/wpp/secret.key` und `/etc/wpp/restic.pass` außerhalb des Servers auf. Ohne sie lässt sich kein Backup wiederherstellen.

**Aktualisieren**

```bash
cd wp-plattform && git pull
cd deploy && sudo ./install.sh
```

## Neuaufbau aus dem Backup

Du brauchst den Zugang zum Backup-Ziel sowie die aufbewahrten Dateien `secret.key` und `restic.pass`. Zeige zuerst die DNS-Einträge für `<admin-domain>` und `db.<admin-domain>` auf den neuen Server.

```bash
# auf dem neuen Server, BEVOR install.sh läuft
sudo install -d -m 0700 /etc/wpp
sudo install -m 0600 secret.key restic.pass /etc/wpp/
git clone https://github.com/meckpomboy/wp-plattform.git
cd wp-plattform/deploy && sudo ./install.sh     # dasselbe Backup-Ziel angeben
sudo systemctl stop wpp
sudo wpp restore                                # zeigt das Datum der Sicherung und fragt nach
sudo systemctl start wpp                        # Aufgabe „Server wiederherstellen“ im Panel verfolgen
```

Danach die DNS-Einträge der Sites auf den neuen Server zeigen lassen. Schlägt eine Site fehl: Ursache beheben, dann `sudo systemctl stop wpp && sudo wpp restore --sites && sudo systemctl start wpp`. Staging-Kopien werden nicht gesichert und müssen neu geklont werden.

> [!CAUTION]
> Der neue Server schreibt in dasselbe Backup-Ziel und räumt dort sonntags auf. Der alte darf dann nicht mehr dagegen laufen.

## Entwicklung

Voraussetzung ist Go in der Version aus `go.mod`. Der Entwicklungsmodus braucht kein Docker und legt seine Daten in `.wpp-dev/` ab. Anmeldung und CSRF-Schutz bleiben auch hier aktiv.

```bash
export WPP_DEV=1                    # PowerShell: $env:WPP_DEV = "1"
go run ./cmd/wpp user add admin
go run ./cmd/wpp serve              # http://127.0.0.1:8090
```

```bash
go build ./cmd/wpp
go test ./...
go vet ./...
gofmt -l .
```

## Dokumente

- [PROJEKT.md](PROJEKT.md): verbindliche Spezifikation mit Architektur, Sicherheitsmodell und Meilensteinen
- [docs/entwurf.html](docs/entwurf.html): klickbarer UI-Entwurf mit Beispieldaten (herunterladen und im Browser öffnen)

Daten zu Sicherheitslücken: [Wordfence Intelligence](https://www.wordfence.com/threat-intel/).
