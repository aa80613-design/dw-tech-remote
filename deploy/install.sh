#!/usr/bin/env bash
# DW Tech 홈페이지 서버 설치/업데이트 스크립트 (Ubuntu 24.04)
# 사용법: sudo bash /opt/dw-tech-remote/deploy/install.sh [서버주소] [도메인]
#   서버주소를 생략하면 이 서버의 공인 IP를 사용합니다.
#   도메인을 주면 /etc/dwtech/domain 에 저장하고 HTTPS 인증서(Let's Encrypt)를 발급합니다.
#   한 번 저장한 도메인은 이후 dwtech-update 때도 계속 사용합니다.
set -euo pipefail

APP_DIR=/opt/dw-tech-remote
DATA_DIR=/var/lib/dwtech
DL_DIR=$DATA_DIR/dl
KEY_FILE=/opt/rustdesk/data/id_ed25519.pub

if [ "$(id -u)" -ne 0 ]; then echo "sudo 로 실행해 주세요."; exit 1; fi

HOST_ADDR="${1:-$(curl -fsS https://checkip.amazonaws.com | tr -d '[:space:]')}"
echo "== 서버 주소: $HOST_ADDR"
mkdir -p /etc/dwtech
if [ -n "${2:-}" ]; then
  if ! printf '%s' "$2" | grep -Eq '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'; then
    echo "도메인 형식이 올바르지 않습니다: $2"; exit 1
  fi
  printf '%s\n' "$2" > /etc/dwtech/domain
fi
DOMAIN="$(tr -d '[:space:]' < /etc/dwtech/domain 2>/dev/null || true)"
if [ -n "$DOMAIN" ]; then echo "== 도메인: $DOMAIN"; fi

echo "== 패키지 설치"
DEBIAN_FRONTEND=noninteractive apt-get install -y nginx curl python3 certbot >/dev/null

echo "== 서비스 계정과 폴더"
id dwtech >/dev/null 2>&1 || useradd --system --home "$DATA_DIR" --shell /usr/sbin/nologin dwtech
mkdir -p "$DATA_DIR/files" "$DL_DIR"
chown -R dwtech:dwtech "$DATA_DIR"
chmod 750 "$DATA_DIR"
chmod 755 "$DL_DIR"
# nginx 가 dl 폴더를 읽을 수 있도록 상위 폴더 통과만 허용
chmod o+x "$DATA_DIR"

echo "== 고객용 RustDesk 프로그램 준비"
if [ ! -f "$KEY_FILE" ]; then echo "RustDesk 키 파일($KEY_FILE)이 없습니다."; exit 1; fi
KEY="$(tr -d '[:space:]' < "$KEY_FILE")"
TAG="$(curl -fsS https://api.github.com/repos/rustdesk/rustdesk/releases/latest | python3 -c 'import json,sys;print(json.load(sys.stdin)["tag_name"])')"
EXE_NAME="rustdesk-host=${HOST_ADDR},key=${KEY},.exe"
VERSION_FILE="$DL_DIR/.version"
if [ "$(cat "$VERSION_FILE" 2>/dev/null)" != "$TAG|$HOST_ADDR|$KEY" ]; then
  echo "   RustDesk $TAG 내려받는 중..."
  curl -fSL --retry 3 -o "$DL_DIR/.download.part" \
    "https://github.com/rustdesk/rustdesk/releases/download/${TAG}/rustdesk-${TAG}-x86_64.exe"
  find "$DL_DIR" -maxdepth 1 -name 'rustdesk-host=*.exe' -delete
  mv "$DL_DIR/.download.part" "$DL_DIR/$EXE_NAME"
  echo "$TAG|$HOST_ADDR|$KEY" > "$VERSION_FILE"
fi
chmod 644 "$DL_DIR/$EXE_NAME"
CLIENT_URL="/dl/$(python3 -c 'import sys,urllib.parse;print(urllib.parse.quote(sys.argv[1], safe="=,+"))' "$EXE_NAME")"
echo "   제공 파일: $CLIENT_URL"
if [ -f "$APP_DIR/launcher/dist/DWTech-Remote.exe" ]; then
  install -m 644 "$APP_DIR/launcher/dist/DWTech-Remote.exe" "$DL_DIR/DWTech-Remote.exe"
  echo "   전용 실행 프로그램 준비 완료"
fi

echo "== 백엔드 서비스"
cat > /etc/systemd/system/dwtech.service <<EOF
[Unit]
Description=DW Tech homepage API
After=network.target

[Service]
User=dwtech
Group=dwtech
Environment=DWTECH_DATA=$DATA_DIR
Environment=DWTECH_CLIENT_URL=$CLIENT_URL
Environment=DWTECH_DL=$DL_DIR
Environment=DWTECH_RD_HOST=$HOST_ADDR
Environment=DWTECH_RD_KEY=$KEY
ExecStart=/usr/bin/python3 $APP_DIR/server/app.py serve
Restart=always
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR
PrivateTmp=true
MemoryMax=150M

[Install]
WantedBy=multi-user.target
EOF

echo "== nginx 설정"
SITE=/etc/nginx/sites-available/dwtech
ACME_DIR=/var/www/certbot
mkdir -p /etc/nginx/snippets "$ACME_DIR"
cp "$APP_DIR/deploy/nginx-app.conf" /etc/nginx/snippets/dwtech-app.conf
rm -f /etc/nginx/sites-enabled/default
ln -sf "$SITE" /etc/nginx/sites-enabled/dwtech

# IP 주소로 들어오는 요청(이전에 받은 런처 호환용)은 HTTP 로 계속 서비스
write_plain_site() {
  cat > "$SITE" <<EOF
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;
    location ^~ /.well-known/acme-challenge/ { root $ACME_DIR; default_type text/plain; }
    include snippets/dwtech-app.conf;
}
EOF
}

CERT_DIR="/etc/letsencrypt/live/$DOMAIN"
write_plain_site
nginx -t
systemctl reload nginx 2>/dev/null || systemctl restart nginx

if [ -n "$DOMAIN" ] && [ ! -f "$CERT_DIR/fullchain.pem" ]; then
  echo "== HTTPS 인증서 발급: $DOMAIN, www.$DOMAIN"
  if ! certbot certonly --webroot -w "$ACME_DIR" -d "$DOMAIN" -d "www.$DOMAIN" \
      --cert-name "$DOMAIN" --non-interactive --agree-tos --register-unsafely-without-email \
      --deploy-hook "systemctl reload nginx"; then
    echo "== 경고: 인증서를 받지 못했습니다. 도메인 DNS 가 이 서버($HOST_ADDR)를 가리키는지 확인하세요."
  fi
fi

if [ -n "$DOMAIN" ] && [ -f "$CERT_DIR/fullchain.pem" ]; then
  echo "== HTTPS 설정"
  cat >> "$SITE" <<EOF

# 도메인으로 들어오면 HTTPS 로 보냄
server {
    listen 80;
    listen [::]:80;
    server_name $DOMAIN www.$DOMAIN;
    location ^~ /.well-known/acme-challenge/ { root $ACME_DIR; default_type text/plain; }
    location / { return 301 https://$DOMAIN\$request_uri; }
}

server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name $DOMAIN www.$DOMAIN;
    ssl_certificate $CERT_DIR/fullchain.pem;
    ssl_certificate_key $CERT_DIR/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_session_cache shared:dwtech_ssl:5m;
    add_header Strict-Transport-Security "max-age=31536000" always;
    include snippets/dwtech-app.conf;
}
EOF
  nginx -t
fi

echo "== 관리 명령 설치"
cat > /usr/local/bin/dwtech-setpass <<EOF
#!/usr/bin/env bash
exec sudo -u dwtech env DWTECH_DATA=$DATA_DIR /usr/bin/python3 $APP_DIR/server/app.py setpass
EOF
cat > /usr/local/bin/dwtech-update <<EOF
#!/usr/bin/env bash
set -e
cd $APP_DIR && sudo git pull --ff-only && sudo bash deploy/install.sh "$HOST_ADDR"
EOF
chmod 755 /usr/local/bin/dwtech-setpass /usr/local/bin/dwtech-update

systemctl daemon-reload
systemctl enable --now dwtech >/dev/null 2>&1
systemctl restart dwtech
systemctl reload nginx || systemctl restart nginx
sleep 1
if curl -fsS http://127.0.0.1/api/site >/dev/null; then
  if [ -n "$DOMAIN" ] && [ -f "/etc/letsencrypt/live/$DOMAIN/fullchain.pem" ]; then
    echo "== 완료: https://$DOMAIN 에서 홈페이지가 열립니다."
  else
    echo "== 완료: http://$HOST_ADDR 에서 홈페이지가 열립니다."
  fi
else
  echo "== 경고: API 응답이 없습니다. 'sudo journalctl -u dwtech -n 50' 으로 확인하세요."
  exit 1
fi
