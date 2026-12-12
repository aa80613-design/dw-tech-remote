#!/usr/bin/env bash
# DW Tech 홈페이지 서버 설치/업데이트 스크립트 (Ubuntu 24.04)
# 사용법: sudo bash /opt/dw-tech-remote/deploy/install.sh [서버주소]
#   서버주소를 생략하면 이 서버의 공인 IP를 사용합니다.
set -euo pipefail

APP_DIR=/opt/dw-tech-remote
DATA_DIR=/var/lib/dwtech
DL_DIR=$DATA_DIR/dl
KEY_FILE=/opt/rustdesk/data/id_ed25519.pub

if [ "$(id -u)" -ne 0 ]; then echo "sudo 로 실행해 주세요."; exit 1; fi

HOST_ADDR="${1:-$(curl -fsS https://checkip.amazonaws.com | tr -d '[:space:]')}"
echo "== 서버 주소: $HOST_ADDR"

echo "== 패키지 설치"
DEBIAN_FRONTEND=noninteractive apt-get install -y nginx curl python3 >/dev/null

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
cp "$APP_DIR/deploy/nginx.conf" /etc/nginx/sites-available/dwtech
ln -sf /etc/nginx/sites-available/dwtech /etc/nginx/sites-enabled/dwtech
rm -f /etc/nginx/sites-enabled/default
nginx -t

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
  echo "== 완료: http://$HOST_ADDR 에서 홈페이지가 열립니다."
else
  echo "== 경고: API 응답이 없습니다. 'sudo journalctl -u dwtech -n 50' 으로 확인하세요."
  exit 1
fi
