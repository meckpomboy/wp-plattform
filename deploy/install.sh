#!/usr/bin/env bash
# Prepares an Ubuntu 24.04 test VPS: Docker, firewall, fail2ban, restic,
# Caddy, MariaDB, Portainer and the wpp-wordpress images. Safe to re-run.
# Usage: sudo ./install.sh [--harden-ssh]
set -Eeuo pipefail

readonly SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly APP_DIR=/opt/wpp
readonly POOL=10.200.0.0/16
readonly PHP_VERSIONS=(8.4 8.3)

log() { printf '\n==> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
trap 'die "failed at line $LINENO"' ERR

HARDEN_SSH=0
for arg in "$@"; do
  case "$arg" in
    --harden-ssh) HARDEN_SSH=1 ;;
    *) die "unknown option: $arg" ;;
  esac
done

[[ $EUID -eq 0 ]] || die "run as root"
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]] || die "Ubuntu 24.04 required"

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

log "wpp-wordpress images"
for v in "${PHP_VERSIONS[@]}"; do
  docker build --pull --build-arg "PHP_VERSION=$v" -t "wpp-wordpress:php$v" "$SRC_DIR/wordpress"
done

log "Caddy, MariaDB, Portainer"
install -d -m 0755 "$APP_DIR" "$APP_DIR/caddy"
install -m 0644 "$SRC_DIR/compose.yml" "$APP_DIR/compose.yml"
install -m 0644 "$SRC_DIR/caddy/Caddyfile" "$APP_DIR/caddy/Caddyfile"
docker compose -f "$APP_DIR/compose.yml" up -d --wait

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
Portainer: on your PC run
  ssh -p $ssh_port -L 9443:127.0.0.1:9443 root@<server>
then open https://localhost:9443 (self-signed certificate).
Setup token: docker logs portainer

Store /etc/wpp/secret.key and /etc/wpp/restic.pass somewhere outside this server.
MSG
