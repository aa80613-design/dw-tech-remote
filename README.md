# DW Tech 원격지원 홈페이지

병의원 전산 원격지원 홈페이지와 관리자 페이지입니다. RustDesk 자체 서버와 함께 동작합니다.

## 구성

| 경로 | 내용 |
|---|---|
| `web/index.html` | 홈페이지 + 관리자 화면 (한 파일) |
| `server/app.py` | 백엔드 API (Python 표준 라이브러리만 사용, SQLite 저장) |
| `deploy/install.sh` | 서버 설치·업데이트 스크립트 |
| `deploy/nginx.conf` | 웹서버 설정 |

## 원격 연결 흐름

1. 관리자 화면 **원격 세션** 탭에서 6자리 코드 발급 → 고객에게 전달 (1시간 유효)
2. 고객이 홈페이지에 코드 입력 → 원격 프로그램 받기 (서버 주소·키가 파일 이름에 들어 있어 설정 불필요)
3. 고객이 프로그램 화면의 ID·일회용 비밀번호를 홈페이지에 입력
4. 관리자 화면에 "연결 대기"로 표시 → **RustDesk로 바로 연결** 버튼 또는 복사 후 연결
5. 끝나면 **완료 처리** (저장된 원격 비밀번호 삭제)

## 서버 명령

```bash
# 처음 설치 (서버에서)
sudo git clone https://github.com/aa80613-design/dw-tech-remote /opt/dw-tech-remote
sudo bash /opt/dw-tech-remote/deploy/install.sh

# 관리자 비밀번호 설정/변경 (직접 입력)
dwtech-setpass

# GitHub 최신 코드로 업데이트
dwtech-update

# 로그 보기
sudo journalctl -u dwtech -n 50
```

## 데이터 위치 (서버)

- `/var/lib/dwtech/dwtech.db` — 접수 내역, 세션, 사이트 문구, 관리자 비밀번호(해시)
- `/var/lib/dwtech/files/` — 자료실 업로드 파일
- `/var/lib/dwtech/dl/` — 고객용 RustDesk 프로그램

비밀번호나 키 같은 비밀 정보는 이 저장소에 넣지 않습니다.

## 도메인 연결 후 (HTTPS)

도메인의 A 레코드를 서버 IP로 지정한 뒤:

```bash
sudo apt-get install -y certbot python3-certbot-nginx
sudo certbot --nginx -d 도메인주소
```

HTTPS 적용 전에는 관리자 로그인과 원격 비밀번호가 암호화되지 않은 채로 전송되므로, 실제 고객 운영은 HTTPS 적용 후에 시작하세요.
