#!/usr/bin/env bash
# Prepares a fresh Debian 12 e2-micro for the Readmark stack. Idempotent: safe to run again.
#
#   sudo bash vm-setup.sh [deploy-public-key-file]
#
# - 1 GB swapfile (the VM has 1 GB of RAM)
# - Docker Engine + compose plugin from Docker's official apt repository
# - user `deploy` in the docker group, with ~/readmark and optionally an authorized SSH key
# - unattended-upgrades for security updates
# - ufw allowing only 22, 80 and 443 (plus 443/udp for HTTP/3)
set -euo pipefail

if [ "$(id -u)" -ne 0 ]; then
	echo "run as root: sudo bash $0" >&2
	exit 1
fi

DEPLOY_USER=deploy
PUBKEY_FILE=${1:-}
export DEBIAN_FRONTEND=noninteractive

echo "== swap"
if ! grep -qx /swapfile <<<"$(swapon --show=NAME --noheadings)"; then
	if [ ! -f /swapfile ]; then
		fallocate -l 1G /swapfile
		chmod 600 /swapfile
		mkswap /swapfile
	fi
	swapon /swapfile
fi
grep -q '^/swapfile ' /etc/fstab || echo '/swapfile none swap sw 0 0' >>/etc/fstab
echo 'vm.swappiness=10' >/etc/sysctl.d/99-readmark-swap.conf
sysctl -q --system

echo "== packages"
apt-get update -q
apt-get install -y -q ca-certificates curl gnupg ufw unattended-upgrades apt-listchanges

echo "== docker"
install -m 0755 -d /etc/apt/keyrings
if [ ! -s /etc/apt/keyrings/docker.asc ]; then
	curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
	chmod a+r /etc/apt/keyrings/docker.asc
fi
# shellcheck source=/dev/null
. /etc/os-release
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian ${VERSION_CODENAME} stable" \
	>/etc/apt/sources.list.d/docker.list
apt-get update -q
apt-get install -y -q docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
systemctl enable --now docker

echo "== deploy user"
if ! id -u "$DEPLOY_USER" >/dev/null 2>&1; then
	adduser --disabled-password --gecos "" "$DEPLOY_USER"
fi
usermod -aG docker "$DEPLOY_USER"
home=$(getent passwd "$DEPLOY_USER" | cut -d: -f6)
install -d -m 0750 -o "$DEPLOY_USER" -g "$DEPLOY_USER" "$home/readmark"
install -d -m 0700 -o "$DEPLOY_USER" -g "$DEPLOY_USER" "$home/.ssh"
if [ -n "$PUBKEY_FILE" ]; then
	key=$(cat "$PUBKEY_FILE")
	touch "$home/.ssh/authorized_keys"
	grep -qxF "$key" "$home/.ssh/authorized_keys" || echo "$key" >>"$home/.ssh/authorized_keys"
	chown "$DEPLOY_USER:$DEPLOY_USER" "$home/.ssh/authorized_keys"
	chmod 600 "$home/.ssh/authorized_keys"
fi

echo "== unattended-upgrades"
cat >/etc/apt/apt.conf.d/20auto-upgrades <<'CONF'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
APT::Periodic::AutocleanInterval "7";
CONF
systemctl enable --now unattended-upgrades

echo "== firewall"
ufw default deny incoming
ufw default allow outgoing
ufw allow 22/tcp
ufw allow 80/tcp
ufw allow 443/tcp
ufw allow 443/udp
ufw --force enable

echo "== done"
docker --version
docker compose version
swapon --show
ufw status verbose
