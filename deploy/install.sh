#!/usr/bin/env bash
# Prepares an Ubuntu 24.04 test VPS: Docker, firewall, fail2ban, restic,
# Caddy, MariaDB, Portainer, the wpp-wordpress images and the panel. Safe to re-run.
# Usage: sudo ./install.sh [--harden-ssh] [--acme-staging]
# The admin domain and ACME mail are asked once, or taken from
# WPP_ADMIN_DOMAIN and WPP_ACME_EMAIL.
# The Storage Box for backups is asked once; leave it empty to skip.
set -Eeuo pipefail

readonly SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly APP_DIR=/opt/wpp
readonly POOL=10.200.0.0/16
readonly PHP_VERSIONS=(8.4 8.3)
readonly GO_IMAGE=golang:1.27.4
readonly ENV_FILE=/etc/wpp/wpp.env

log() { printf '\n==> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
trap 'die "failed at line $LINENO"' ERR

HARDEN_SSH=0
ACME_STAGING=0
for arg in "$@"; do
  case "$arg" in
    --harden-ssh) HARDEN_SSH=1 ;;
    --acme-staging) ACME_STAGING=1 ;;
    *) die "unknown option: $arg" ;;
  esac
done

[[ $EUID -eq 0 ]] || die "run as root"
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || die "Ubuntu 24.04 required"

# Both values end up in the Caddy configuration, so they are validated strictly.
env_value() { [[ ! -f $ENV_FILE ]] || sed -n "s/^$1=//p" "$ENV_FILE" | tail -n 1; }
admin_domain=${WPP_ADMIN_DOMAIN:-$(env_value WPP_ADMIN_DOMAIN)}
acme_email=${WPP_ACME_EMAIL:-$(env_value WPP_ACME_EMAIL)}
[[ -n $admin_domain ]] || read -rp "Admin domain (e.g. panel.example.com): " admin_domain
[[ -n $acme_email ]] || read -rp "E-mail for Let's Encrypt: " acme_email
admin_domain=${admin_domain,,}
domain_re='^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$'
mail_re='^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$'
[[ ${#admin_domain} -le 253 && $admin_domain =~ $domain_re ]] || die "invalid admin domain"
[[ $acme_email =~ $mail_re ]] || die "invalid e-mail address"

backup_repo=$(env_value RESTIC_REPOSITORY)
box_user="" box_host=""
if [[ -z $backup_repo ]]; then
  read -rp "Storage Box sub-account user for backups (empty = skip): " box_user
  if [[ -n $box_user ]]; then
    read -rp "Storage Box host name: " box_host
    # Both values end up in the SSH configuration.
    [[ $box_user =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "invalid Storage Box user"
    [[ $box_host =~ $domain_re ]] || die "invalid Storage Box host"
  fi
fi

log "Base packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y ca-certificates curl ufw fail2ban unattended-upgrades restic openssl

log "Docker daemon settings"
daemon_json=$(cat <<JSON
{
  "default-address-pools": [{ "base": "$POOL", "size": 24 }],
  "log-driver": "json-file",
  "log-opts": { "max-size": "10m", "max-file": "3" }
}
JSON
)
install -d -m 0755 /etc/docker
restart_docker=0
if [[ ! -f /etc/docker/daemon.json ]]; then
  printf '%s\n' "$daemon_json" > /etc/docker/daemon.json
  restart_docker=1
elif ! grep -qF "$POOL" /etc/docker/daemon.json; then
  die "/etc/docker/daemon.json exists without pool $POOL; merge it manually"
fi

log "Docker Engine"
if ! command -v docker >/dev/null; then
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  cat > /etc/apt/sources.list.d/docker.sources <<SOURCES
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: $VERSION_CODENAME
Components: stable
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/docker.asc
SOURCES
  apt-get update
  apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
elif ((restart_docker)); then
  systemctl restart docker
fi
systemctl enable --now docker

log "Firewall"
# awk must read all input: an early exit kills sshd with SIGPIPE and fails under pipefail.
ssh_port=$(sshd -T | awk '$1 == "port" && !p { p = $2 } END { print p }')
[[ -n $ssh_port ]] || die "cannot detect SSH port"
ufw default deny incoming
ufw default allow outgoing
# Containers must not reach the host SSH service (rule order matters).
ufw deny from "$POOL" to any port "$ssh_port" proto tcp
ufw allow "$ssh_port"/tcp
ufw allow 80/tcp
ufw allow 443/tcp
ufw --force enable

log "Block cloud metadata service for containers"
cat > /etc/systemd/system/wpp-firewall.service <<UNIT
[Unit]
Description=Block cloud metadata access from containers
After=docker.service
Requires=docker.service
PartOf=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'iptables -C DOCKER-USER -s $POOL -d 169.254.169.254 -j DROP 2>/dev/null || iptables -I DOCKER-USER -s $POOL -d 169.254.169.254 -j DROP'

[Install]
WantedBy=multi-user.target docker.service
UNIT
systemctl daemon-reload
systemctl enable wpp-firewall.service
systemctl restart wpp-firewall.service

log "fail2ban and automatic security updates"
cat > /etc/fail2ban/jail.d/wpp.conf <<JAIL
[sshd]
enabled = true
port = $ssh_port
backend = systemd
JAIL
# WordPress logins are only limited here: 5 POSTs to wp-login.php in 10 minutes.
# Caddy marks a login attempt with "wpp_login" (internal/caddy). The address is tied to
# the field order of Caddy, and quotes in request data are escaped, so neither can be faked.
cat > /etc/fail2ban/filter.d/wpp-wplogin.conf <<'FILTER'
[Definition]
failregex = "request":\{"remote_ip":"[^"]*","remote_port":"\d*","client_ip":"<HOST>","proto":"[^"]*",.*"wpp_login":"yes"
datepattern = "ts":{EPOCH}
FILTER
cat >> /etc/fail2ban/jail.d/wpp.conf <<'JAIL'

[wpp-wplogin]
enabled = true
filter = wpp-wplogin
backend = polling
logpath = /var/log/wpp/caddy/access.log
port = http,https
maxretry = 5
findtime = 10m
bantime = 1h
JAIL
install -d -m 0750 /var/log/wpp/caddy
touch /var/log/wpp/caddy/access.log
systemctl enable fail2ban
systemctl restart fail2ban
cat > /etc/apt/apt.conf.d/20auto-upgrades <<'APT'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
APT

log "Directories and secrets"
install -d -m 0700 /etc/wpp /var/lib/wpp /var/lib/wpp/certs /var/lib/wpp/dumps /var/lib/wpp/packages
install -d -m 0750 /var/log/wpp/caddy
# /run is cleared on reboot, so let systemd recreate the socket directory.
echo 'd /run/wpp/caddy 0700 root root -' > /etc/tmpfiles.d/wpp.conf
systemd-tmpfiles --create /etc/tmpfiles.d/wpp.conf
new_secret() { [[ -s $1 ]] || (umask 077; "${@:2}" > "$1"); }
new_secret /etc/wpp/secret.key openssl rand 32
new_secret /etc/wpp/restic.pass openssl rand -base64 32
new_secret /etc/wpp/mariadb_root.pass openssl rand -hex 32

if [[ -n $box_user ]]; then
  log "Backup target"
  [[ -f /etc/wpp/backup_ed25519 ]] || ssh-keygen -q -t ed25519 -N "" -C wpp-backup -f /etc/wpp/backup_ed25519
  ssh-keyscan -p 23 -t ed25519 "$box_host" > /etc/wpp/known_hosts
  [[ -s /etc/wpp/known_hosts ]] || die "cannot read the host key of $box_host"
  echo "Host key fingerprint (compare it with the one in the Hetzner documentation):"
  ssh-keygen -lf /etc/wpp/known_hosts
  read -rp "Does it match? [y/N] " answer
  [[ $answer == [yY] ]] || die "host key not confirmed"
  cat > /etc/ssh/ssh_config.d/wpp-backup.conf <<SSHCONF
Host wpp-backup
  HostName $box_host
  User $box_user
  Port 23
  IdentityFile /etc/wpp/backup_ed25519
  IdentitiesOnly yes
  UserKnownHostsFile /etc/wpp/known_hosts
  StrictHostKeyChecking yes
  ServerAliveInterval 60
SSHCONF
  if ! echo pwd | sftp -q -o BatchMode=yes -b - wpp-backup >/dev/null 2>&1; then
    echo "Install the backup key; enter the password of the sub-account once."
    ssh-copy-id -s -p 23 -i /etc/wpp/backup_ed25519.pub -o UserKnownHostsFile=/etc/wpp/known_hosts "$box_user@$box_host"
  fi
  backup_repo=sftp:wpp-backup:wpp-repo
fi
if [[ -n $backup_repo ]]; then
  export RESTIC_REPOSITORY=$backup_repo RESTIC_PASSWORD_FILE=/etc/wpp/restic.pass
  restic cat config >/dev/null 2>&1 || restic init
fi

log "wpp-wordpress images"
for v in "${PHP_VERSIONS[@]}"; do
  docker build --pull --build-arg "PHP_VERSION=$v" -t "wpp-wordpress:php$v" "$SRC_DIR/wordpress"
done

log "Caddy, MariaDB, Portainer, CrowdSec"
install -d -m 0755 "$APP_DIR" "$APP_DIR/caddy"
install -m 0644 "$SRC_DIR/compose.yml" "$APP_DIR/compose.yml"
install -m 0644 "$SRC_DIR/caddy/Caddyfile" "$APP_DIR/caddy/Caddyfile"
install -d -m 0755 "$APP_DIR/crowdsec"
install -m 0644 "$SRC_DIR/crowdsec/acquis.yaml" "$APP_DIR/crowdsec/acquis.yaml"
docker compose -f "$APP_DIR/compose.yml" up -d --wait caddy mariadb portainer
# Only observes, so a problem here must not stop the installation.
docker compose -f "$APP_DIR/compose.yml" up -d crowdsec || printf 'WARNING: CrowdSec did not start; see: docker logs crowdsec
'
docker compose -f "$APP_DIR/compose.yml" up -d mailpit || printf 'WARNING: Mailpit did not start; see: docker logs mailpit
'
# Adminer starts only on demand; fetching it now keeps the first click fast.
docker pull -q adminer:5.5.1
# Object cache of the sites; containers start with --pull never.
docker pull -q redis:7.4-alpine

log "Panel binary (built in a $GO_IMAGE container)"
build_dir=$(mktemp -d)
revision=$(git -C "$SRC_DIR/.." rev-parse --short HEAD 2>/dev/null || echo dev)
docker run --rm -e CGO_ENABLED=0 \
  -v "$SRC_DIR/..:/src:ro" -v "$build_dir:/out" -v wpp_gocache:/go -w /src "$GO_IMAGE" \
  go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$revision" -o /out/wpp ./cmd/wpp

log "Panel service"
getent ahosts "$admin_domain" >/dev/null || printf 'WARNING: %s does not resolve yet; no certificate until it points here.\n' "$admin_domain"
(
  umask 077
  printf 'WPP_ADMIN_DOMAIN=%s\nWPP_ACME_EMAIL=%s\nWPP_ACME_STAGING=%s\n' "$admin_domain" "$acme_email" "$ACME_STAGING" > "$ENV_FILE.new"
  # Keep any other settings that were added by hand.
  [[ ! -f $ENV_FILE ]] || grep -vE '^WPP_(ADMIN_DOMAIN|ACME_EMAIL|ACME_STAGING)=' "$ENV_FILE" >> "$ENV_FILE.new" || true
  if [[ -n $backup_repo ]] && ! grep -q '^RESTIC_REPOSITORY=' "$ENV_FILE.new"; then
    printf 'RESTIC_REPOSITORY=%s\n' "$backup_repo" >> "$ENV_FILE.new"
  fi
  mv "$ENV_FILE.new" "$ENV_FILE"
)
install -m 0644 "$SRC_DIR/wpp.service" /etc/systemd/system/wpp.service
systemctl daemon-reload
systemctl stop wpp.service
# Keep a copy of the database before a new version migrates it.
if [[ -f /var/lib/wpp/panel.db ]]; then
  install -d -m 0700 /var/lib/wpp/before-update
  rm -f /var/lib/wpp/before-update/panel.db*
  cp -p /var/lib/wpp/panel.db* /var/lib/wpp/before-update/
fi
install -m 0755 "$build_dir/wpp" /usr/local/bin/wpp
rm -rf "$build_dir"
systemctl enable --now wpp.service
# On start the panel loads the Caddy configuration with all routes.

curl -fsS -o /dev/null --retry 10 --retry-delay 1 --retry-connrefused http://127.0.0.1:8090/login ||
  die "panel did not start; see: journalctl -u wpp"

if ((HARDEN_SSH)); then
  log "SSH hardening"
  [[ -s /root/.ssh/authorized_keys ]] || die "no SSH key for root; refusing to disable passwords"
  cat > /etc/ssh/sshd_config.d/00-wpp.conf <<'SSH'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
SSH
  sshd -t
  systemctl reload ssh
fi

log "Done"
cat <<MSG
Panel: https://$admin_domain
Create the first admin (the TOTP key is shown once, so do not pipe or log it):
  wpp user add <name>

Portainer: on your PC run
  ssh -p $ssh_port -L 9443:127.0.0.1:9443 root@<server>
then open https://localhost:9443 (self-signed certificate).
Setup token: docker logs portainer

Store /etc/wpp/secret.key and /etc/wpp/restic.pass somewhere outside this server.
Without them a backup cannot be restored. Turn on automatic Storage Box snapshots:
they protect the backups if this server is compromised.
MSG
