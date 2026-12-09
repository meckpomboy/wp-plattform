# WP-Plattform – Projektbeschreibung

Schlanke, selbst gehostete Hosting-Verwaltung nach dem Bedienungsvorbild von Plesk. Ein Admin verwaltet auf **einem** Ubuntu-Server WordPress- und WooCommerce-Sites inklusive Domains, SSL, Datenbanken, Plugins, Themes, Updates, Staging und Backups.

Leitlinien: **benutzerfreundlich, zuverlässig, sicher, wenig bewegliche Teile.**

Visueller Entwurf (klickbar, Beispieldaten): `docs/entwurf.html` im Browser öffnen. Das umgesetzte Aussehen zeigt `docs/design-v2.html`: hell und dunkel mit Umschalter, einklappbare Navigation, auf dem Handy untere Leiste, per Web-App-Manifest auf den Startbildschirm (ohne Offline-Betrieb).
Online: https://claude.ai/artifact/T66G1jPWPPKtGbz24Qa2Yb

---

## 1. Annahmen

- Ein Server (Hetzner VPS, Ubuntu 24.04 LTS), ein Admin.
- DNS wird extern verwaltet (z. B. Hetzner DNS). In Phase 2 ist Cloudflare optional per API möglich.
- Kein eigener Mailserver. WordPress verschickt Mails über ein SMTP-Plugin (WP Mail SMTP in den Vorlagen).
- Annahme: Die SMTP-Zugangsdaten werden je Site manuell in WordPress eingetragen; das Panel verwaltet sie nicht.
- DNS-Einträge für die Admin-Domain, `db.<admin-domain>` und jede `staging.<domain>` werden vorab extern angelegt.
- Hinweise „(zu testen)“ markieren Verhalten von Werkzeugen, das nicht nachgeprüft ist und auf dem Test-VPS bestätigt werden muss.
- Die Backups liegen auf einer Hetzner Storage Box (SFTP) oder einem anderen restic-kompatiblen Ziel.
- Das Panel läuft als Root-Dienst, weil es Docker steuert. Das wird über das Sicherheitsmodell abgesichert (Abschnitt 4).

## 2. Stack

| Bereich | Wahl | Begründung |
|---|---|---|
| Panel | **Go** (≥ 1.26), ein einziges Binary | keine Laufzeitabhängigkeiten, einfache Installation |
| HTTP/Routing | `net/http` (Routing-Muster seit Go 1.22) | kein Framework nötig |
| UI | `html/template`, schlichtes CSS, wenig Vanilla-JS, Assets per `embed` | kein Node-Build |
| Schrift | IBM Plex Sans und Mono (OFL) als woff2 per `embed`, Lizenzdatei liegt bei | eigener Charakter ohne CDN |
| Panel-Daten | **SQLite** über `modernc.org/sqlite` (ohne CGO) | eine Datei, leicht zu sichern |
| 2FA | TOTP (`github.com/pquerna/otp`) | Standard-Authenticator-Apps |
| Passwörter | bcrypt (`golang.org/x/crypto/bcrypt`) | |
| Domain-Normalisierung | `golang.org/x/net/idna` | IDN-Domains als Punycode |
| Terminal-Eingabe | `golang.org/x/term` | verdeckte Passworteingabe |
| Webserver/TLS | **Caddy 2** im Container (Standard-Image ohne Zusatzmodule), `network_mode: host` | automatisches HTTPS, Konfiguration per Admin-API |
| Datenbank | **MariaDB 11.8 LTS**, ein Container | eine Instanz, pro Site eigene DB und eigener Benutzer |
| WordPress | eigenes Image `wpp-wordpress` auf Basis von `wordpress:php<version>-apache` (8.4 Standard, 8.3 Ausweichversion), mit WP-CLI und rsync | ein Container pro Site, WP-CLI per `docker exec -u www-data` |
| Backups | **restic** (nativ auf dem Host, per apt) | verschlüsselt, dedupliziert |
| Docker-Steuerung | `docker`-CLI per `exec.Command` | weniger Abhängigkeiten als das SDK |
| DB-Ansicht | **Adminer** (Container bei Bedarf) | |
| Angriffserkennung | **CrowdSec 1.8**, ein Container | wertet das Caddy-Log aus, sperrt vorerst nichts (4.12) |
| Container-Ansicht | **Portainer CE** (`lts`), nur 127.0.0.1:9443 | Einsicht und Fehlersuche per SSH-Tunnel |
| Schutz | UFW, fail2ban, unattended-upgrades | |

> Hinweis: Ursprünglich war `php-fpm` vorgesehen. Weil Caddy dann die Site-Volumes einbinden müsste, ist es mit dem Apache-Image pro Site deutlich einfacher, und die Sites sind besser isoliert.

- Alle Images sind per Version und Digest gepinnt, Downloads im Dockerfile (WP-CLI) per Prüfsumme verifiziert.
- `wpp-wordpress` setzt die PHP-Limits `upload_max_filesize`, `post_max_size` und `max_execution_time`.
- PHP-Version pro Site wählbar: `wpp-wordpress:php8.4` und `wpp-wordpress:php8.3`. Nur diese Werte werden akzeptiert. Offen: Digest-Pinning der Basis-Images.
- Portainer hat Zugriff auf `docker.sock` und ist damit root-gleich. Er ist nie öffentlich erreichbar. Vom Panel verwaltete Container werden nicht in Portainer geändert.

## 3. Architektur

```
Internet :80/:443
   │
   ▼
[Caddy]  (Host-Netz, Admin-API nur über Unix-Socket)
   │  TLS: Let's Encrypt (HTTP-01) oder eigenes Zertifikat
   │  Header, xmlrpc-Sperre, Access-Log (für fail2ban)
   ├──► <admin-domain>     →  127.0.0.1:8090  [Panel, Go]
   │                                             ├─ SQLite /var/lib/wpp/panel.db
   │                                             └─ steuert docker / WP-CLI / restic
   ├──► db.<admin-domain>  →  127.0.0.1:8092  [Adminer-Proxy im Panel] → 127.0.0.1:8091 [Adminer, nur bei Bedarf]
   └──► <site-domain>      →  127.0.0.1:<port>  [wp-<slug>]  ── Netz net-<slug> ── [mariadb]
                                                (je Site eigenes Docker-Netz, MariaDB hängt in jedem)
restic ──► Storage Box (nachts, vor Updates, vor Live-Schalten)
```

**Komponenten und Pfade**

| Was | Wo |
|---|---|
| Panel-Binary | `/usr/local/bin/wpp` (systemd-Dienst `wpp.service`) |
| Konfiguration (inkl. `RESTIC_REPOSITORY`) | `/etc/wpp/wpp.env` (Rechte 0600) |
| Master-Schlüssel (Secrets in SQLite) | `/etc/wpp/secret.key` (32 Byte, 0600) |
| restic-Passwort | `/etc/wpp/restic.pass` (0600) |
| Panel-DB | `/var/lib/wpp/panel.db` |
| Eigene Zertifikate | `/var/lib/wpp/certs/<domain>.{crt,key}` (Schlüssel 0600, read-only in Caddy eingebunden) |
| Paket-Bibliothek | `/var/lib/wpp/packages/<typ>-<slug>/<version>.zip` |
| DB-Dumps für Backups | `/var/lib/wpp/dumps/` (0700, Dumps 0600, nach dem Backup gelöscht) |
| Caddy-Admin-Socket | `/run/wpp/caddy/admin.sock` (Verzeichnis 0700) |
| Caddy-Access-Log | `/var/log/wpp/caddy/` (mit Rotation) |
| Docker-Compose für die Basisdienste | `/opt/wpp/compose.yml` (Caddy, MariaDB, Portainer, CrowdSec) |
| MariaDB-Root-Passwort | `/etc/wpp/mariadb_root.pass` (0600) |
| Site-Container | `wp-<slug>`, Volume `wp-<slug>`, Netz `net-<slug>` |
| Staging-Container | `wp-<slug>-stg`, Volume `wp-<slug>-stg`, Netz `net-<slug>-stg` |
| Datenbank je Site | DB `wp_<slug>`, Benutzer `u_<slug>` (`-` wird zu `_`, Staging mit Endung `_stg`) |

**Ports**
- Öffentlich: 22, 80, 443.
- Nur auf localhost: Panel 8090, Adminer 8091, Adminer-Proxy 8092, Portainer 9443, Sites ab 18000 (wird fortlaufend vergeben und in SQLite gespeichert). Veröffentlichte Container-Ports immer mit `127.0.0.1:`, denn UFW filtert Docker-Ports nicht.
- Die Caddy-Admin-API hat keinen TCP-Port.

**Docker-Netze**
- `install.sh` setzt in `/etc/docker/daemon.json` `default-address-pools` (Basis `10.200.0.0/16`, Größe 24). Die Standard-Pools reichen nur für etwa 30 Netze.

**MariaDB**
- MariaDB veröffentlicht keinen Port und läuft mit `MARIADB_ROOT_HOST=localhost`.
- Das Panel verbindet MariaDB mit `--alias mariadb` mit jedem Site-Netz. Beim Start und nach jedem Compose-Lauf gleicht es alle Netzverbindungen mit SQLite ab, weil Compose sie beim Neuerzeugen verliert (zu testen).
- Das Panel spricht MariaDB per `docker exec` an. `-e MYSQL_PWD` wird **ohne Wert** übergeben, der Wert steht nur in `cmd.Env`. SQL mit Passwörtern geht über stdin (`docker exec -i`).
- Pro Benutzer gilt `MAX_USER_CONNECTIONS`, keine globalen Rechte; `_` und `%` im DB-Namen werden beim `GRANT` maskiert.

**Secrets und Prozessargumente**
- Secrets stehen nie in Kommandozeilen-Argumenten.
- `wp core install --prompt=admin_password` erhält das Passwort über stdin (zu testen).
- Container-Secrets kommen aus einer temporären `--env-file` (0600), die danach gelöscht wird. Sie bleiben per `docker inspect` lesbar (nur root); das ist akzeptiert.

**Caddy-Konfiguration**
- Das Panel erzeugt die **komplette** Caddy-JSON-Konfiguration aus SQLite und lädt sie über den Unix-Socket (`/load`, aufgerufen mit `docker exec -i caddy caddy reload --force --config -`). Es gibt keine Teil-Patches, damit SQLite die einzige Quelle der Wahrheit bleibt. Lehnt Caddy die Konfiguration ab, bleibt die alte aktiv, und die auslösende Änderung wird zurückgenommen.
- Jede erzeugte Konfiguration enthält die `admin`-Einstellung mit dem Unix-Socket.
- Caddy startet mit `caddy run --resume`; `/data` und `/config` sind persistent eingebunden (sonst gehen Zertifikate und Konfiguration beim Neuerzeugen verloren).
- Caddy läuft mit `cap_drop: ALL`, `cap_add: NET_BIND_SERVICE`, `no-new-privileges` und read-only Dateisystem (zu testen). Schreibbar sind nur Daten, Config, Log und Socket-Verzeichnis. `/etc/wpp` und `docker.sock` werden nie eingebunden.
- Pro Site gilt eine Route: Host-Match für `domain` und optional `www.domain` (mit Weiterleitung auf die Hauptdomain), Sicherheits-Header, `/xmlrpc.php*` → 403, dann `reverse_proxy 127.0.0.1:<port>`. Caddy macht kein Rate-Limit.
- Für Domains mit eigenem Zertifikat: `tls.certificates.load_files` und `automatic_https.skip_certificates`.

## 4. Sicherheitsmodell

**Bedrohungen und Vertrauensgrenzen:** Der wahrscheinlichste Angriff ist eine kompromittierte WordPress-Site. Alles, was aus Containern kommt (Ausgaben, Volume-Inhalte, DB-Inhalte), gilt für das root-Panel als feindlich. Das Backup-Ziel darf einem kompromittierten Server nicht ausgeliefert sein.

1. **Panel-Zugang:** nur über HTTPS auf der Admin-Domain. Login mit Passwort (bcrypt) und TOTP-2FA, beides ist Pflicht. Ein TOTP-Zeitschritt gilt nur einmal.
2. **Sessions:** 32 Byte Zufallswert, neue Session-ID nach dem Login. In SQLite wird nur der SHA-256-Hash gespeichert. Das Cookie heißt `__Host-wpp` und ist `HttpOnly`, `Secure` und `SameSite=Strict`. Die Sitzung läuft nach 12 Stunden ab oder nach 60 Minuten Inaktivität.
3. **CSRF:** Token pro Session in jedem Formular. Bei POST muss der `Origin`-Header exakt der Admin-Origin sein, auch bei `/login`; fehlt er, wird abgelehnt. Ohne vollständige Session erreichbar sind nur `/login`, der 2FA-Schritt und statische Assets.
4. **Brute-Force (Panel):** maximal 5 Fehlversuche pro IP in 15 Minuten, danach 15 Minuten Sperre, zusätzlich eine wachsende Verzögerung pro Konto. Die Client-IP ist nur der letzte Eintrag von `X-Forwarded-For` und nur, wenn die Anfrage von 127.0.0.1 kommt.
5. **Optional:** IP-Allowlist für die Admin-Domain in Caddy.
6. **Isolation:** Jede Site hat ihr eigenes Docker-Netz. Sites erreichen sich gegenseitig nicht. MariaDB-Benutzer haben nur Rechte auf ihre eigene DB. Site- und Adminer-Container laufen mit:
   - Speicherlimit (Standard 512 MB, pro Site einstellbar), `--cpus`, `--pids-limit`, Log-Rotation, `--restart unless-stopped` (Adminer ohne Neustart)
   - `--security-opt no-new-privileges`, `--cap-drop ALL` plus nur die im Test nötigen Capabilities (Site-Container: CHOWN, SETUID, SETGID, NET_BIND_SERVICE, FOWNER, DAC_OVERRIDE; die letzten beiden braucht der Entrypoint des WordPress-Images, auf dem Test-VPS bestätigt. Adminer: zu testen)
   - nie `docker.sock`, nie Host-Bind-Mounts (einzige Ausnahme für `docker.sock`: Portainer)
   - Firewall: aus den Site-Netzen sind 169.254.169.254 (`DOCKER-USER`) und Host-Dienste (INPUT) außer 80/443 gesperrt
7. **Container-Aufrufe:** Jedes `docker exec` in Site-Container läuft mit `-u www-data`, nie mit `--allow-root` oder `--privileged`. Jeder Aufruf hat ein Timeout und eine Ausgabegrenze. Ausgaben werden strikt als JSON geparst und validiert, Steuerzeichen vor dem Job-Log entfernt. Lesende WP-CLI-Befehle nutzen `--skip-plugins --skip-themes`, soweit das Ergebnis dadurch nicht verfälscht wird.
8. **Secrets** (DB-Passwörter, API-Tokens) werden in SQLite mit AES-256-GCM verschlüsselt: zufälliger 12-Byte-Nonce je Verschlüsselung, Schlüsselversion im Format, AAD = Tabelle, Spalte, Datensatz-ID. Den Schlüssel liefert `/etc/wpp/secret.key`. Fehlt er oder passt er nicht, startet das Panel nicht und erzeugt nie stillschweigend einen neuen. Das restic-Passwort liegt außerhalb von SQLite in `/etc/wpp/restic.pass`. Secrets erscheinen nie in Logs, Job-Ausgaben, Fehlermeldungen oder Argumenten.
9. **Befehlsausführung:** immer `exec.CommandContext(ctx, name, args...)` mit Timeout, nie über eine Shell mit zusammengesetzten Strings. Alle Eingaben werden validiert:
   - Slug `^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`, eindeutig, Endung `-stg` reserviert
   - WP.org-Slug `^[a-z0-9][a-z0-9-]*$`
   - Domain per Regex plus IDNA, normalisiert (Punycode, klein, ohne Punkt am Ende); eindeutig über `domain`, `www.`, `staging.`, Admin-Domain und `db.<admin-domain>`; IP-Adressen, Wildcards und `{` werden abgelehnt
10. **Uploads** (ZIP, Zertifikate):
    - Grenzen: Upload 100 MB, entpackt 500 MB, 20.000 Einträge
    - Genau ein Wurzelordner, Plugin-Header bzw. `style.css` vorhanden; abgelehnt werden `..`, absolute Pfade, Backslashes, doppelte Einträge, Symlinks und Spezialdateien
    - Version `^[0-9A-Za-z][0-9A-Za-z._+-]{0,31}$` ohne `..`; der Slug kommt aus dem Wurzelordner und folgt der WP.org-Slug-Regel; der Upload-Dateiname wird ignoriert
    - Das Panel entpackt nie auf den Host, sondern liest nur die Header im Speicher. Vor jeder Installation wird `sha256` geprüft.
    - Zertifikate werden als PEM neu kodiert geschrieben, der Dateiname stammt nur aus der validierten Domain.
11. **Host-Härtung** durch das Installationsskript: UFW (22, 80, 443), SSH nur mit Schlüssel und ohne Root-Passwort, fail2ban (sshd und wp-login über das Caddy-Log), unattended-upgrades.
12. **WP-Härtung** pro Vorlage (Standard: alles an): `DISALLOW_FILE_EDIT`, `DISABLE_WP_CRON` mit echtem Cron alle 5 Minuten (das Panel führt `wp cron event run --due-now` aus), PHP-Ausführung in `wp-content/uploads` gesperrt (Apache-Konfiguration im Image), Sicherheits-Header (HSTS, X-Frame-Options, Referrer-Policy). Der Login-Schutz für `wp-login.php` läuft **nur über fail2ban**: 5 POST-Anfragen in 10 Minuten pro IP führen zur Sperre. Caddy erkennt die Anfrage am normalisierten Pfad (auch kodiert geschrieben) und markiert sie im Access-Log mit `wpp_login`; fail2ban zählt nur diese Markierung.
    - **CrowdSec (Stufe 1, nur beobachtend):** Container `crowdsec` liest das Caddy-Access-Log. Kein Bouncer, also keine Sperren; `DISABLE_ONLINE_API` ist gesetzt, es gehen keine Signale nach außen. Erst nach Auswertung auf dem Test-VPS folgt die Entscheidung über Sperren (Firewall-Bouncer), WAF (AppSec) und die Anzeige im Panel.
13. **Panel-Header:** strikte CSP (`default-src 'self'; frame-ancestors 'none'`) und HSTS; keine Inline-Skripte oder Inline-Styles.
14. **Sensible Aktionen** (Paket-Upload, WP-CLI-Befehle in Vorlagen, Site-Löschen, Restore, Live-Schalten, Dump-Download, WordPress-Benutzer anlegen, ändern oder löschen) verlangen erneut den TOTP-Code und werden in `audit_log` festgehalten.
15. **Image-Updates:** `unattended-upgrades` patcht keine Container. Monatlich und bei Sicherheitsmeldungen läuft ein Wartungsjob: Images aktualisieren, `wpp-wordpress` neu bauen, Container nach einem Backup mit gleichem Volume neu erzeugen, bei Fehler zurück auf das alte Image. Das Panel zeigt das Image-Alter. Vor einem Panel-Update wird die Panel-DB gesichert.

## 5. Datenmodell (SQLite, Entwurf)

```
users(id, username, pw_hash, totp_secret_enc, totp_last_step, created_at)
sessions(id_hash, user_id, csrf, mfa_done, created_at, last_seen, ip)   -- mfa_done=0: nur 2FA-Schritt, 5 Minuten gültig
login_attempts(id, ip, ts)
sites(id, slug, domain, www, title, template_id, port, status, is_staging, parent_site_id,
      db_name, db_user, db_pass_enc, basic_auth_hash, mem_limit, php_version, created_at)
templates(id, name, locale, timezone, permalink, remove_samples, woocommerce,
          hardening_json, extra_wpcli, created_at, updated_at)
template_packages(template_id, package_id, activate, position)
packages(id, kind[plugin|theme], source[wporg|zip], slug, name, created_at)
package_versions(id, package_id, version, path, sha256, uploaded_at)   -- nur source=zip
certs(domain, issuer, not_before, not_after, last_error, updated_at)  -- eigene Zertifikate: Dateien certs/<domain>.{crt,key}
backups(id, site_id, snapshot_id, kind[daily|manual|pre-restore|pre-update|pre-push|final], size, created_at)
jobs(id, kind, site_id, params_json, status[queued|running|done|failed], log, created_at, started_at, finished_at)
                            -- params_json ohne Klartext-Secrets
inventory(site_id, kind[core|plugin|theme], slug, version, new_version, checked_at)  -- new_version leer = aktuell
audit_log(id, user_id, action, target, ip, ts)
vulns(id, kind, slug, version, fixed_in, title, rating, score, url, notice, checked_at)  -- Sites ergeben sich aus inventory
hardening(site_id, no_file_edit, no_web_cron, checked_at)
settings(key, value)        -- ACME-Mail, ACME-CA, Backup-Zeit, Aufbewahrung, Admin-Domain, Wordfence-API-Key (verschlüsselt), …
```

Migrationen liegen als nummerierte SQL-Dateien im Code (`embed`) und werden beim Start ausgeführt.

## 6. Aufgaben-System (Jobs)

- Alle länger laufenden Aktionen sind Jobs: Site anlegen oder löschen, klonen, live schalten, Updates, Backup, Restore, Zertifikat anfordern, Lücken-Check, Wartung.
- Ein einzelner Worker arbeitet die Jobs nacheinander ab. Das ist einfach und vermeidet Konflikte.
- Jeder Schritt hat ein Timeout und schreibt eine Logzeile (`✓ Schritt` / `✗ Fehler: …`). Die UI fragt `/jobs/{id}/log` alle 1–2 Sekunden ab.
- Beim Start werden verwaiste `running`-Jobs auf `failed` gesetzt.
- Der Scheduler merkt sich den letzten Lauf in `settings`. Ein während des Stillstands verpasster Lauf wird einmal nachgeholt. Täglich um 02:30 läuft die „Panel-Wartung“ (abgelaufene Sitzungen und alte Anmeldeversuche entfernen); sie lässt sich auch auf der Seite „Aufgaben“ starten.
- Bei einem Fehler rollt der Job zurück, soweit das sinnvoll ist (Regel für das Anlegen siehe 7.3).
- Schlägt ein Backup vor Update, Live-Schalten oder Löschen fehl, bricht die Aktion ab.
- WP-Cron läuft **außerhalb** der Queue, mit eigenem Timeout, pro Site nie parallel; er pausiert bei Restore, Update und Live-Schalten. Auf Staging läuft kein Cron.
- Scheduler (Goroutine): tägliches Backup (Standard 03:00), Prüfung auf Core-, Plugin- und Theme-Updates (04:00, Ergebnis in `inventory`), Lücken-Check (05:00, nach der Update-Prüfung), WP-Cron jede 5 Minuten, Zertifikatsprüfung täglich und `restic forget --prune` wöchentlich.

## 7. Phase 1 – Umfang und Abnahmekriterien

### 7.1 Installation
- `install.sh` für Ubuntu 24.04: Admin-Domain, ACME-Mail und Backup-Ziel abfragen; Docker installieren und `daemon.json` setzen; UFW, Firewall-Regeln, fail2ban, unattended-upgrades, restic; Verzeichnisse, `secret.key` und `restic.pass` anlegen; SSH-Schlüssel nur für Backups und `known_hosts` einrichten (Storage Box: eigener Unterbenutzer, Port 23); `restic init`; `wpp-wordpress`-Image bauen; Caddy, MariaDB und Portainer per Compose starten; Panel-Binary und systemd-Dienst einrichten; den ersten Admin anlegt man danach selbst mit `wpp user add` (gibt die TOTP-URI aus; nicht aus dem Skript heraus, damit der TOTP-Schlüssel nicht in einem Installationsprotokoll landet). Dockerfile und Compose-Datei werden mitgeliefert. Das Backup-Ziel (Storage Box, Port 23) wird einmal abgefragt und kann leer bleiben; der Zugang steht als SSH-Host `wpp-backup` in `/etc/ssh/ssh_config.d/`, der Host-Schlüssel wird beim Einrichten bestätigt. Das Panel wird auf dem Server in einem `golang`-Container gebaut. Die Caddy-Konfiguration mit der Route zur Admin-Domain lädt das Panel selbst beim Start. Mit `--acme-staging` kommen die Zertifikate vom Let's-Encrypt-Staging-Endpunkt. SSH-Härtung nur mit `--harden-ssh`.
- Das Skript fordert auf, `secret.key` und `restic.pass` außerhalb des Servers zu verwahren.
- **Abnahme:** Auf einem frischen VPS läuft nach `install.sh` das Panel auf `https://<admin-domain>` mit gültigem Zertifikat. Login mit 2FA funktioniert.

### 7.2 Login und Übersicht
- Login, Logout, 2FA, Rate-Limit.
- Übersicht: Liste „Zu erledigen“ (Domain, Problem, Aktion; auch fehlgeschlagene Backups), darunter eine Statuszeile (Sites, letztes Backup, nächster Zertifikatsablauf, offene Updates), die Sites und die letzten Jobs. Keine Kennzahl-Kacheln.
- Gestaltung: Linien statt Karten, ein Akzent (Petrol), Farbe nur bei Handlungsbedarf, Status immer als Symbol plus Wort, Domains in Mono, kompakte Tabellenzeilen mit Zeilenmenü (⋯). Hell und Dunkel.

### 7.3 Site anlegen und löschen
- Formular: Domain, www ja/nein, Titel, Vorlage, PHP-Version, Admin-Benutzer, Admin-E-Mail, Speicherlimit, SSL (Let's Encrypt oder eigenes), Staging gleich mitanlegen ja/nein.
- Ablauf: DNS-Check → Netz und Volume → DB und Benutzer → Container starten und auf `wp-config.php` warten → `wp core install` → Vorlage anwenden (Sprache, Zeitzone, Permalinks, Beispielinhalte entfernen, Pakete, WooCommerce, Härtung, zusätzliche WP-CLI-Befehle) → Caddy neu laden → Zertifikat prüfen → erstes Backup.
- Das Admin-Passwort wird zufällig erzeugt und **einmalig** aus dem Speicher angezeigt. Es wird nie in SQLite oder `jobs.log` geschrieben.
- Fehler bis einschließlich „Vorlage anwenden“ führen zum vollständigen Rollback (Container, Volume, Netz, DB, Benutzer, Route). Fehler bei Zertifikat oder erstem Backup lassen die Site bestehen und erzeugen eine Warnung mit Wiederholen-Button.
- Beim Löschen musst du die Domain eintippen. Vorher kommt ein optionales letztes Backup, dann werden Container, Volume, Netz, DB, Benutzer und Route entfernt. Staging wird mitgelöscht. Snapshots gelöschter Sites bleiben 30 Tage und werden danach entfernt.
- **Abnahme:** Mit der Vorlage „WooCommerce“ entsteht in unter 3 Minuten eine erreichbare Site mit HTTPS und allen Vorlagen-Paketen aktiv. Ein Fehler bis zum Anwenden der Vorlage hinterlässt keine Reste.

**Stand Meilenstein 3:** ohne Vorlage, eigenes Zertifikat, Staging, erstes und letztes Backup (Meilensteine 4, 6, 7, 8). Als Server-Adressen für den DNS-Check gelten die Adressen der Admin-Domain und der Netzwerkschnittstellen.

### 7.4 SSL
- **Let's Encrypt automatisch** über Caddy (HTTP-01). Eine Domain kommt erst nach bestandenem DNS-Check (A/AAAA zeigen auf die Server-IP) in die automatische Ausstellung. Bei Abweichung wird der Grund angezeigt (Ist- und Soll-IP).
- Pro Domain gibt es „Jetzt anfordern“. Das Panel lädt die Konfiguration mit `Cache-Control: must-revalidate` neu (sonst ist ein gleicher `/load` wirkungslos), schickt einen HTTPS-Request an die Domain und liest das Ablaufdatum per TLS-Handshake auf 127.0.0.1 mit SNI. Fehlergründe liest es aus dem Caddy-Log (zu testen) und speichert sie in `certs.last_error`.
- Es gibt kein „Erneuern“: Caddy erneuert selbst, abhängig von der Restlaufzeit.
- Die ACME-CA ist einstellbar (Staging-Endpunkt für Tests).
- **Eigenes Zertifikat hochladen:** Zertifikat, Schlüssel und optional die Kette. Das Panel prüft, ob Schlüssel und Zertifikat zusammenpassen (`tls.X509KeyPair`), ob die Domain abgedeckt ist (`VerifyHostname`) und wann das Zertifikat abläuft.
- Warnung in der Übersicht: bei Let's Encrypt, wenn weniger als ein Viertel der Laufzeit übrig ist; bei eigenen Zertifikaten 30 Tage vor Ablauf.
- Ein eigenes Zertifikat gehört zur Site-Domain. Deckt es `www` nicht ab, bleibt `www` bei Let's Encrypt. „Zurück zu Let's Encrypt“ löscht die Dateien.
- **Abnahme:** Wenn DNS falsch zeigt, siehst du eine klare Fehlermeldung. Nach der Korrektur und „Jetzt anfordern“ ist das Zertifikat aktiv. Ein hochgeladenes Zertifikat wird ausgeliefert, und Caddy fordert für diese Domain kein LE-Zertifikat an.

### 7.5 Paket-Bibliothek
- Eigene Plugins und Themes als ZIP hochladen, mit Versionen. Version und Name werden aus dem Plugin-Header bzw. `style.css` gelesen.
- wordpress.org-Pakete per Slug eintragen. Beim Speichern prüft das Panel per wordpress.org-API, ob es den Slug gibt.
- Pakete auf bestehenden Sites installieren und aktualisieren: Die ZIP wird über stdin (`docker exec -i -u www-data … tee`) nach `/tmp` im Container geschrieben, damit sie auf dem Host nur für root lesbar bleibt; dann folgt `wp plugin install /tmp/x.zip --force [--activate]` als `www-data`.
- Ansicht „Genutzt in“: Vorlagen und Sites (Stand der letzten Update-Prüfung).
- Löschen aus der Bibliothek (mit TOTP, in `audit_log`): nur wenn keine Vorlage das Paket enthält; bei eigenen ZIPs werden alle Versionen entfernt. Auf Sites installierte Erweiterungen bleiben unberührt.
- wordpress.org lässt sich in der Bibliothek durchsuchen; die Abfrage macht das Panel, nicht der Browser.
- Seite „Updates“: eine Zeile pro Paket über alle Sites, Auswahl, Bestätigung mit Versionen und Sites, dann ein Job je Site. Die Versionshistorie steht auf der Paketseite.
- **Abnahme:** Eine hochgeladene ZIP lässt sich einer Vorlage zuordnen und landet beim Anlegen einer Site aktiviert dort. Eine neue Version lässt sich per Klick auf einer bestehenden Site einspielen.

### 7.6 Vorlagen
- Löschen mit TOTP und Eintrag in `audit_log`. Bestehende Sites bleiben unberührt, die Pakete in der Bibliothek ebenfalls.
- Felder: Name, Pakete (Reihenfolge, aktivieren ja/nein, höchstens ein Theme aktiv; ohne Angabe bleibt das WordPress-Standardtheme), Sprache, Zeitzone, Permalinks, Beispielinhalte entfernen, WooCommerce ja/nein, Härtungsoptionen sowie zusätzliche WP-CLI-Befehle (eine Zeile pro Befehl, ohne führendes `wp`).
- Zusätzliche Befehle zerlegt das Panel selbst in Argumente (nur Anführungszeichen; keine Shell, Variablen, Pipes oder Umleitungen) und führt sie als `docker exec -u www-data wp-<slug> wp <args…>` mit 120 s Timeout aus. Abgelehnt werden `--allow-root`, `--ssh`, `--http`, `--path`, `--require`, `--exec`. Diese Sperrliste verhindert Fehlbedienung, ist aber keine Sicherheitsgrenze; die Grenze ist der Container. Die Befehle werden im Klartext gespeichert und dürfen keine Secrets enthalten.
- Änderungen an einer Vorlage gelten nur für neue Sites.
- Mitgelieferte Startvorlagen: Firmenseite, WooCommerce, Blog, Leer.
- Härtungsoptionen der Vorlage: Datei-Editor sperren und System-Cron. PHP-Sperre in `uploads` und Sicherheits-Header gelten immer.

### 7.7 Plugins, Themes und Kern pro Site
- Listen über `wp plugin list --format=json` bzw. `wp theme list --format=json` mit Version, verfügbarem Update und Status.
- Aktionen: aktivieren, deaktivieren, aktualisieren (einzeln oder alle), löschen; Core-Update; Minor-Auto-Updates an oder aus.
- **Vor jedem Update über das Panel läuft automatisch ein Backup** (`kind=pre-update`), ebenso vor dem Löschen eines Plugins oder Themes. Ohne Backup-Ziel sind Updates und Löschen gesperrt. Aktivieren und Deaktivieren wirken sofort. Gelöscht werden nur inaktive Erweiterungen.
- Nach jedem Update über das Panel folgt ein Prüfaufruf (Startseite und `wp-login.php`; HTTP 5xx oder PHP-Fatal gilt als Fehler). Bei Fehler erscheint eine Warnung mit „Stand vor Update wiederherstellen“, ohne automatischen Rücksprung.
- Automatische Minor-Updates von WordPress laufen ohne Vorab-Backup; sie sind nur durch das tägliche Backup abgesichert.

- **Objektcache (Redis):** Schalter pro Site. Eigener Container `redis-<slug>` im Netz der Site (Alias `redis`, kein veröffentlichter Port, ohne Passwort, 64 MB mit `allkeys-lru`, ohne Persistenz, nicht im Backup). Einschalten installiert und aktiviert das Plugin Redis Object Cache, setzt `WP_REDIS_HOST` und `WP_REDIS_PREFIX` und führt `wp redis enable` aus; bei Fehler wird der Container wieder entfernt. Ausschalten: `wp redis disable`, Konstanten entfernen, Container löschen (das Plugin bleibt). Löschen und Neuaufbau einer Site behandeln den Container mit, Staging und Testkopien bekommen `WP_REDIS_DISABLED`.
- **Mail-Fänger (Mailpit), nur zum Testen:** ein gemeinsamer Container `mailpit` aus `deploy/compose.yml`. Das Panel verbindet ihn pro Site mit deren Netz (Alias `mailpit`, SMTP-Port 1025 nur im Docker-Netz, ohne Anmeldung). Die Oberfläche bindet an `127.0.0.1:8025` und ist nur per SSH-Tunnel erreichbar. Verbundene Sites sehen über den gemeinsamen Container die Mails der anderen; nicht für Sites mit echten Kunden. Löschen einer Site trennt ihn vom Netz.
- **FAQ-Bot:** Schalter pro Site. Das Panel legt ein Must-Use-Plugin (`wp-content/mu-plugins/wpp-faq-bot.php` und `wpp-faq-bot/`) in den Container; die Dateien sind ins Binary eingebettet. Der Bot ist regelbasiert (Fragenliste, Stichwortabgleich im Browser), ohne KI, ohne externe Anfragen, ohne Speicherung. Fragen, Stichwörter, Kontaktdaten und Farbe pflegt der Kunde im `wp-admin` unter „FAQ-Bot“. Die Beispielfragen werden einmalig als Entwurf angelegt. Ausschalten entfernt nur die Dateien, die Fragen bleiben. „Plugin aktualisieren“ schreibt die Dateien neu. Nicht für Testkopien.
- **PHP-Version wechseln:** Backup, Container mit dem neuen Image und gleichem Volume neu erzeugen, Prüfaufruf, bei Fehler zurück auf die alte Version. Staging übernimmt beim Klonen die Version von Live und kann zum Testen abweichen.

**WordPress-Benutzer (Tab „Benutzer“ pro Site, auch Staging)**
- Liste über `wp user list --format=json` (Login, E-Mail, Rolle). Das Panel speichert keine WordPress-Benutzer in SQLite.
- Aktionen: anlegen, Rolle ändern, Passwort neu setzen, löschen. Beim Löschen ist ein Benutzer für die Inhalte Pflicht (`--reassign`). Der letzte Administrator kann weder gelöscht noch herabgestuft werden.
- Passwörter erzeugt das Panel zufällig und zeigt sie **einmalig** an. Übergabe an WP-CLI nur über stdin (`--prompt=user_pass`, zu testen), nie als Argument. Diese Aktionen laufen direkt im Request, nicht als Job, damit kein Passwort in `params_json` oder Job-Logs gelangt.
- Validierung: Login `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,59}$`, E-Mail ohne führendes `-`, Rolle nur aus `wp role list`, Benutzer-ID nur Ziffern. Das Panel verschickt keine Mails an die Benutzer.
- Anlegen, Rollenwechsel, Passwort und Löschen verlangen TOTP und stehen in `audit_log`.
- **Abnahme:** Ein neu angelegter Benutzer kann sich mit der angezeigten Kombination anmelden. Nach „Passwort neu setzen“ gilt das alte nicht mehr. Das Passwort steht in keinem Log.

### 7.8 Staging
- Beim Live-Schalten wählt man „nur Dateien“ oder „alles“. „Nur Dateien“: `wp-content/themes` und `plugins` werden gespiegelt, `uploads` nur ergänzt, die Datenbank von Live bleibt (Theme-Wechsel und Aktivierungen stehen dort und werden nicht übernommen).
- „Testkopie“: eigenständige Kopie auf einer beliebigen Domain, geschützt wie Staging, ohne Weg zurück. Für große Umbauten wandert nur Code über die Paket-Bibliothek.
- Stand der Umsetzung: Alle Abschaltungen stecken in einem mu-Plugin (`wpp-staging.php`), die Datenbank wird dafür nicht verändert. Beim Live-Schalten bleiben `wp-config.php` von Live und dieses Plugin außen vor. Die WooCommerce-Warnung steht immer da. Nächtliche Backups laufen nur für Live-Sites. „Staging gleich mitanlegen“ im Formular „Neue Site“ fehlt noch.
- „Live → Staging klonen“: vorher DNS-Check für `staging.<domain>`; DB-Dump importieren, Volume kopieren, `wp search-replace --all-tables-with-prefix --skip-columns=guid` (alte URL → `staging.<domain>`, auch `www` und JSON-escapte URLs), `blog_public=0` und `X-Robots-Tag: noindex`.
- Staging ist **immer per Basic-Auth** geschützt (Caddy; Passwort einmalig angezeigt, nur der Hash gespeichert) und hat eigene DB-Zugangsdaten und Salts.
- Beim Klonen werden Mailversand (mu-plugin, Filter `pre_wp_mail`), automatische Updates, Zahlungsarten, Webhooks, Cron und geplante WooCommerce-Aktionen deaktiviert.
- Annahme: Andere ausgehende HTTP-Anfragen bleiben auf Staging erlaubt, damit Plugin-Updates und Lizenzprüfungen funktionieren.
- „Staging → Live schalten“: Backup der Live-Site, dann der umgekehrte Weg. DB-Zugang, Salts und die Staging-Abschaltungen werden nicht übernommen, `blog_public` erhält den bisherigen Live-Wert. Das Panel warnt, dass alle Dateien aus Staging Live ersetzen, bei WooCommerce zusätzlich deutlich, dass Bestellungen seit dem letzten Klonen überschrieben werden. Die Bestätigung erfolgt durch Eintippen der Domain.
- Volumes werden nur in einem Wegwerf-Container kopiert (nur Quell- und Zielvolume, `--network none`), nie durch Host-Prozesse, die in ein Volume schreiben. Dumps werden mit dem DB-Benutzer der Zielsite und `mariadb --sandbox` importiert, nie als DB-root (zu testen).
- **Abnahme:** Klonen und Zurückspielen funktionieren ohne falsche URLs (auch nicht in serialisierten Daten). Staging verschickt keine Mails und ist ohne Basic-Auth nicht erreichbar.

### 7.9 Backups
- Repository aus `wpp.env` (`RESTIC_REPOSITORY`), Passwort aus `/etc/wpp/restic.pass` (`RESTIC_PASSWORD_FILE`). Für SFTP gilt ein eigener SSH-Schlüssel nur für Backups.
- **Schutz vor Löschen:** Das Ziel muss Stände vorhalten, die vom VPS aus nicht löschbar sind: automatische Storage-Box-Snapshots (Verwaltungszugang bzw. API-Token liegt nicht auf dem Server) oder ein Append-only-Ziel mit `prune` von außerhalb (Unterstützung durch die Storage Box zu testen).
- Pro Site: `mariadb-dump --single-transaction` in `/var/lib/wpp/dumps/<slug>.sql`, dann `restic backup` mit dem Volume-Mountpoint und dem Dump, Tags `site:<slug>` und `kind:<…>`.
- **Panel-Sicherung** täglich: konsistenter SQLite-Snapshot (`VACUUM INTO`), `certs/`, `packages/` und `wpp.env`, Tags `panel` und `kind:daily`; ohne Sites entfällt sie, damit ein leerer neuer Server keine neuere Sicherung erzeugt. Zurückgespielt wird auf einem neuen Server mit `wpp restore` (Panel gestoppt, Bestätigung per Eingabe, nur wenn das Panel keine Sites hat): Es nimmt die neueste Panel-Sicherung, prüft den Schlüssel, übernimmt Datenbank, Zertifikate und Pakete (nicht `wpp.env`), verwirft Sitzungen, offene Jobs und Staging-Kopien und stellt den Job „Server wiederherstellen“ ein. Er baut jede Site aus ihrem neuesten Snapshot auf (ohne `pre-restore`). Fehlgeschlagene Sites wiederholt `wpp restore --sites`. `secret.key` und `restic.pass` verwahrt der Admin offline.
- Zeitplan täglich und manuell. Aufbewahrung: 7 Tage, 4 Wochen, 6 Monate gelten nur für `kind:daily` (`forget --tag kind:daily --group-by host,tags`). Andere Arten (`manual`, `pre-restore`, `pre-update`, `pre-push`, `final`) bleiben 30 Tage (eigener Lauf mit `--keep-within 30d`). Aufgeräumt wird sonntags nach dem nächtlichen Backup. Snapshots gelöschter Sites werden 30 Tage nach dem Löschen entfernt, aber nur für Sites, die dieses Panel selbst gelöscht hat.
- Wiederherstellen per Klick: prüfen, dass der Snapshot das Tag `site:<slug>` trägt; Sicherungs-Snapshot erstellen; Container stoppen; `restic restore` in ein temporäres Verzeichnis; Dateien in einem Wegwerf-Container mit `rsync -a --delete` ins Volume (damit kein Schadcode liegen bleibt); DB neu anlegen und mit dem Site-Benutzer und `mariadb --sandbox` importieren; Container starten; Prüfaufruf wie in 7.7.
- Schlägt ein Schritt nach dem Sicherungs-Snapshot fehl, spielt der Job diesen Snapshot zurück. Gelingt auch das nicht, bleibt die Site als „Fehler“ markiert, und das Job-Log nennt die Snapshot-ID.
- Die Bestätigung erfolgt durch Eintippen der Domain und TOTP.
- **Abnahme:** Restore einer Site auf einen früheren Stand funktioniert ohne manuelle Schritte. Der Wiederaufbau auf einem leeren Server aus Backup, `secret.key` und `restic.pass` funktioniert.

### 7.10 Sicherheit
- **Lücken-Check täglich:** WordPress-Kern sowie installierte Plugin- und Theme-Versionen aller Sites gegen Wordfence Intelligence v3 abgleichen. Der kostenlose API-Key ist eine Einstellung (verschlüsselt); der Feed wird einmal täglich geladen und lokal abgeglichen (Rate-Limits und Quellenangabe beachten; API-Details zu testen). Ergebnis in `vulns`, Kachel in der Übersicht, Update-Button direkt in der Liste.
- Härtungsstatus anzeigen, gesperrte IPs (fail2ban) anzeigen.
- Stand der Umsetzung: Scanner-Feed (`/api/intelligence/v3/vulnerabilities/scanner`, `Authorization: Bearer`). Annahme: Die Feldnamen entsprechen dem Datenmodell der wordfence-cli; auf dem Test-VPS zu bestätigen. Ein unbekanntes Format gilt als Fehler, nie als „keine Lücken“. Der API-Schlüssel wird auf der Seite „Sicherheit“ eingetragen. Die Übersicht zeigt noch nichts davon.

### 7.11 Datenbank und Adminer
- Tab „Datenbank“ pro Site mit Name, Benutzer, Größe, SQL-Dump herunterladen und „In Adminer öffnen“.
- Adminer läuft als Container `wpp-adminer` und startet erst auf Klick. Er hängt im eigenen Netz `net-adminer`, in dem auch MariaDB ist, und veröffentlicht nur 127.0.0.1:8091.
- Adminer läuft auf einem **eigenen Origin** `db.<admin-domain>`, nie unter dem Origin des Panels (Adminer zeigt Inhalte aus Site-Datenbanken an). Caddy leitet an den separaten Proxy-Listener des Panels (127.0.0.1:8092).
- Zugang nur über ein einmaliges, 30 s gültiges Ticket aus der Panel-Session. Es wird gegen ein eigenes `__Host-`-Cookie getauscht, das an die Panel-Session und genau eine Site gebunden ist. Das Panel-Cookie erreicht Adminer nie. Auf diesem Origin gelten Origin-Prüfung und Adminers eigenes CSRF-Token; auf dem Origin des Panels gibt es keine Ausnahme von der CSRF-Regel.
- **Auto-Login (umgesetzt):** Kein Plugin im Container. Der Proxy schickt nach dem Ticket selbst Adminers Login-Formular und reicht nur Adminers Cookies an den Browser; das DB-Passwort erreicht den Browser nie. Danach lässt er nur Server `mariadb` und den Benutzer der Site zu, sperrt andere Treiber und verwirft jedes POST mit `auth`-Feldern. Auf dem Test-VPS mit Adminer 5.5.1 bestätigt.
- Automatischer Stopp nach 30 Minuten ohne Anfragen.

### 7.12 Weitere Seiten
- Login und 2FA, Einstellungen (ACME-Mail, ACME-CA, Backup-Zeit, Aufbewahrung, Standard-Speicherlimit, Passwort und 2FA; Backup-Ziel und Admin-Domain nur als Anzeige, geändert in `wpp.env`, damit man sich nicht aussperrt; Wordfence-API-Key auf der Seite „Sicherheit“; keine IP-Allowlist), Panel-Benutzer (Liste, anlegen, Passwort oder 2FA zurücksetzen, löschen; alle sind Administratoren, jede Aktion mit TOTP-Code im `audit_log`; das eigene Konto nur in den Einstellungen), Job-Liste und Job-Detail, Bestätigungsseiten für Löschen, Restore und Live-Schalten, einmalige Passwortanzeige, 404/500.
- Jede Liste hat einen Leer-, Fehler- und Ladezustand. Für diese Ansichten ist `docs/entwurf.html` nicht maßgeblich, wo es von dieser Spezifikation abweicht.

## 8. Phase 2 (später)

1. **Cloudflare (optional pro Domain):** API-Token, A-Record automatisch setzen, DNS-01-Challenge (Caddy-Build mit `caddy-dns/cloudflare` über xcaddy), echte Besucher-IP (`trusted_proxies` mit den Cloudflare-IP-Bereichen), optional UFW 80/443 nur für Cloudflare öffnen, Cache leeren nach Updates und Live-Schalten.
2. **Monitoring:** Erreichbarkeit jede Minute, Zertifikate, Speicherplatz, RAM. Benachrichtigung per E-Mail oder Telegram.
3. **Monatlicher Restore-Test:** ein Backup automatisch in einen Wegwerf-Container wiederherstellen und prüfen.
4. ~~Redis-Objektcache~~ umgesetzt, siehe 7.7.
5. **Logs im Panel:** Zugriffe (Caddy), PHP-Fehler, Jobs.
6. WooCommerce-sicheres Live-Schalten (Bestellungen und Kunden ausnehmen), Dateimanager, mehrere Benutzer und Rollen.

## 9. Code-Struktur (Vorschlag)

```
cmd/wpp/main.go             CLI: serve | user add | migrate | version
internal/config/            wpp.env laden
internal/store/             SQLite, Migrationen (embed), Repositories
internal/crypto/            AES-GCM für Secrets
internal/auth/              Login, TOTP, Sessions, CSRF, Rate-Limit
internal/web/               Handler, Templates (embed), statische Assets
internal/jobs/              Queue, Worker, Scheduler
internal/docker/            dünner Wrapper um die docker-CLI
internal/caddy/             JSON-Konfiguration erzeugen, /load über Unix-Socket
internal/mariadb/           DB und Benutzer anlegen/löschen, Dump/Import
internal/wp/                WP-CLI-Aufrufe, JSON parsen
internal/sites/             Anlegen, Löschen, Staging, Vorlage anwenden
internal/packages/          Bibliothek, ZIP-Prüfung, wordpress.org-API
internal/certs/             Upload-Prüfung, Status, DNS-Check
internal/backup/            restic
internal/security/          Lücken-Check, fail2ban-Status
internal/adminer/           Start/Stopp, Ticket, Proxy-Listener
deploy/install.sh
deploy/compose.yml          Caddy, MariaDB, Portainer
deploy/caddy/Caddyfile      Startkonfiguration (nur Admin-Socket)
deploy/wordpress/Dockerfile wpp-wordpress (wp-cli, Apache-Härtung)
deploy/wpp.service
deploy/fail2ban/            Filter und Jails
docs/entwurf.html           klickbarer UI-Entwurf
```

## 10. Reihenfolge der Umsetzung (Meilensteine)

1. Gerüst: `git init`, CLI, Konfiguration, SQLite mit Migrationen, Krypto, Login mit 2FA, Layout nach dem Entwurf.
2. Job-System mit Live-Log und Scheduler; erste Fassung von `install.sh`; Test-VPS (Hetzner, nicht Produktion).
3. Docker-, MariaDB- und Caddy-Wrapper (inkl. Let's Encrypt), `wpp-wordpress`-Image; Site anlegen und löschen ohne Vorlage.
4. Backups und Restore, inkl. Panel-Sicherung.
5. Plugins, Themes, Kern und WordPress-Benutzer pro Site; Backup vor und Prüfaufruf nach Updates.
6. Paket-Bibliothek, Seite „Updates“, Vorlagen, WP-Härtung inkl. fail2ban-Jail für wp-login.
7. SSL-Verwaltung: DNS-Check, Status, Anfordern, eigene Zertifikate.
8. Staging inkl. Basic-Auth.
9. Sicherheit: Lücken-Check, Härtungsstatus, fail2ban-Anzeige.
10. Adminer.
11. Abnahme: `install.sh` und Ende-zu-Ende-Test auf einem frischen Test-VPS, inkl. Wiederaufbau aus dem Backup.

Schritte, die auf spätere Meilensteine angewiesen sind (z. B. erstes Backup beim Anlegen), werden dort ergänzt.

## 11. Tests

- Unit-Tests für Validierung, Caddy-JSON-Erzeugung, ZIP-Prüfung, Zertifikatsprüfung, Krypto und Parser für die WP-CLI-Ausgaben.
- Docker-Aufrufe laufen über ein Interface, damit Ablauf-Tests mit einem Fake-Runner möglich sind (das gilt auch für den Rollback).
- Ende-zu-Ende-Tests nur auf einem Test-VPS. Für Let's-Encrypt-Tests den Staging-Endpunkt verwenden (`acme-staging-v02`), damit keine Rate-Limits greifen.
- Der Fake-Runner-Test prüft, dass kein Secret in den Argumenten vorkommt.
- Alle mit „(zu testen)“ markierten Punkte werden auf dem Test-VPS bestätigt; Abweichungen führen zur Anpassung dieser Datei.
- `WPP_DEV=1`: lokale Pfade, Fake-Runner, Cookie ohne `__Host-`/`Secure` nur auf localhost. Authentifizierung und CSRF bleiben immer aktiv, gebunden wird nur an 127.0.0.1. Daten liegen in `.wpp-dev/` (änderbar mit `WPP_DATA_DIR`); nur bei einer neuen Entwicklungs-Datenbank wird dort ein Schlüssel erzeugt. Der Origin ist `http://127.0.0.1:8090` (nicht `localhost`).
