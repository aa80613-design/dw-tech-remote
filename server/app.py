#!/usr/bin/env python3
"""DW Tech 원격지원 홈페이지 백엔드.

Python 표준 라이브러리만 사용합니다 (추가 설치 불필요).
- 공개 API: 사이트 정보, 지원 접수, 원격 세션 코드 확인/ID·비밀번호 제출, 자료 다운로드
- 관리자 API: 로그인, 사이트 편집, 자료실 업로드, 접수·세션 관리

실행:   python3 app.py serve            (127.0.0.1:8080 에서 대기, nginx 가 앞단)
비밀번호: python3 app.py setpass          (터미널에서 직접 입력)
"""
import getpass
import hashlib
import hmac
import json
import os
import re
import secrets
import sqlite3
import sys
import threading
import time
import urllib.parse
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DATA_DIR = os.environ.get("DWTECH_DATA", "/var/lib/dwtech")
DB_PATH = os.path.join(DATA_DIR, "dwtech.db")
FILES_DIR = os.path.join(DATA_DIR, "files")
HOST = os.environ.get("DWTECH_HOST", "127.0.0.1")
PORT = int(os.environ.get("DWTECH_PORT", "8080"))
# 서버 정보가 들어간 고객용 RustDesk 파일 경로 (install.sh 가 채움)
CLIENT_URL = os.environ.get("DWTECH_CLIENT_URL", "")
DL_DIR = os.environ.get("DWTECH_DL", os.path.join(DATA_DIR, "dl"))
RD_HOST = os.environ.get("DWTECH_RD_HOST", "")
RD_KEY = os.environ.get("DWTECH_RD_KEY", "")
LAUNCHER_FILE = os.path.join(DL_DIR, "DWTech-Remote.exe")

KST = timezone(timedelta(hours=9))
SESSION_TTL = 12 * 3600          # 관리자 로그인 유지 시간
CODE_TTL = 60 * 60               # 원격 세션 코드 유효 시간 (1시간)
MAX_UPLOAD = 300 * 1024 * 1024   # 자료실 업로드 최대 300MB
MAX_JSON = 64 * 1024

TICKET_STATUSES = ["대기중", "진행중", "완료"]

# 업무 카드 2번 (청구 관련 표현은 쓰지 않음)
EMR_SERVICE = {
    "icon": "stethoscope",
    "title": "EMR(전자차트) 연동 오류 · 프로그램 실행 오류 해결",
    "desc": "의사랑·이지스(Eghis) 등 전자차트의 연동 오류와 각종 진료 프로그램이 실행되지 않는 문제를 원인부터 찾아 해결하고, 장비·프로그램 간 연동 작업을 깔끔하게 마무리합니다.",
    "tags": ["EMR 연동 오류", "실행 오류 해결", "프로그램 연동"],
}

DEFAULT_SITE = {
    "brand": {
        "name": "DW Tech",
        "statusMode": "online",
        "heroBadge": "병의원 전용 전산 유지보수 · 원격 기술지원 파트너",
        "heroSubtitle": "진료실·원무과 PC 세팅부터 의사랑·이지스(Eghis) 등 전자차트(EMR) 환경 보조, 처방전 프린터·바코드·네트워크 장애까지 빠르고 정확하게 해결해 드립니다.",
        "phone": "",
        "kakao": "aa8061",
        "hours": "평일 08:30 ~ 19:00 (긴급 예약 가능)",
        "region": "전북 전지역 (전주·군산·익산·완주 등) 및 전국 실시간 원격 지원",
    },
    "services": [
        {"icon": "monitor-cog", "title": "진료실·원무과 PC 세팅 및 유지보수",
         "desc": "듀얼 모니터 구성, 윈도우 최적화, 불필요한 백그라운드 정리 및 정기 하드웨어 점검으로 쾌적한 진료 환경을 유지합니다.",
         "tags": ["진료실 PC", "원무과 수납", "성능 최적화"]},
        EMR_SERVICE,
        {"icon": "printer", "title": "의료 주변기기 · 네트워크 인프라 관리",
         "desc": "처방전 양면 프린터, 라벨 프린터, 바코드 스캐너, 카드단말기 연동 및 원내 유·무선 네트워크·망 분리를 구축합니다.",
         "tags": ["처방전 프린터", "카드단말기", "원내 네트워크"]},
        {"icon": "headset", "title": "원격 긴급 대응 및 신규 개원 컨설팅",
         "desc": "진료 중 발생한 돌발 전산 오류는 원격으로 즉시 조치하며, 신규 개원 및 병원 이전 시 전산 장비 도입과 배선을 설계합니다.",
         "tags": ["실시간 원격", "개원 전산 설계", "장비 이전"]},
    ],
    "targets": [
        "내과 · 가정의학과", "정형외과 · 신경외과", "소아청소년과 · 이비인후과",
        "피부과 · 성형외과", "치과 · 한의원", "의사랑 EMR 환경",
        "이지스(Eghis) EMR 환경", "신규 개원 · 이전 병원",
    ],
}

_db_lock = threading.Lock()
_rate = {}          # (bucket, ip) -> [timestamps]
_rate_lock = threading.Lock()


# ---------------------------------------------------------------------------
# 데이터베이스
# ---------------------------------------------------------------------------
def db():
    conn = sqlite3.connect(DB_PATH, timeout=10)
    conn.row_factory = sqlite3.Row
    return conn


def init_db():
    os.makedirs(FILES_DIR, exist_ok=True)
    with _db_lock, db() as c:
        c.executescript(
            """
            CREATE TABLE IF NOT EXISTS settings (k TEXT PRIMARY KEY, v TEXT NOT NULL);
            CREATE TABLE IF NOT EXISTS tickets (
                id TEXT PRIMARY KEY, clinic TEXT, dept TEXT, phone TEXT, category TEXT,
                desc TEXT, status TEXT, created_at TEXT);
            CREATE TABLE IF NOT EXISTS files (
                id TEXT PRIMARY KEY, name TEXT, category TEXT, size INTEGER, desc TEXT,
                date TEXT, stored TEXT);
            CREATE TABLE IF NOT EXISTS rsessions (
                code TEXT PRIMARY KEY, memo TEXT, status TEXT, rd_id TEXT, rd_pw TEXT,
                clinic TEXT, created_at REAL, submitted_at REAL, expires_at REAL);
            CREATE TABLE IF NOT EXISTS admin_sessions (token TEXT PRIMARY KEY, expires_at REAL);
            """
        )
        cols = [r["name"] for r in c.execute("PRAGMA table_info(files)")]
        if "pw" not in cols:
            c.execute("ALTER TABLE files ADD COLUMN pw TEXT")
        if not c.execute("SELECT 1 FROM settings WHERE k='site'").fetchone():
            c.execute("INSERT INTO settings VALUES ('site', ?)", (json.dumps(DEFAULT_SITE, ensure_ascii=False),))
        else:
            # 예전 문구("청구 프로그램 보조") 카드를 새 문구로 한 번만 바꾼다
            row = c.execute("SELECT v FROM settings WHERE k='site'").fetchone()
            site = json.loads(row["v"])
            changed = False
            for i, srv in enumerate(site.get("services", [])):
                if srv.get("title") == "EMR(전자차트) · 청구 프로그램 보조":
                    site["services"][i] = dict(EMR_SERVICE)
                    changed = True
            if changed:
                c.execute("UPDATE settings SET v=? WHERE k='site'", (json.dumps(site, ensure_ascii=False),))


def get_setting(key, default=None):
    with db() as c:
        row = c.execute("SELECT v FROM settings WHERE k=?", (key,)).fetchone()
    return json.loads(row["v"]) if row else default


def set_setting(key, value):
    with _db_lock, db() as c:
        c.execute("INSERT OR REPLACE INTO settings VALUES (?, ?)", (key, json.dumps(value, ensure_ascii=False)))


def now_kst():
    return datetime.now(KST)


# ---------------------------------------------------------------------------
# 비밀번호 / 로그인 세션
# ---------------------------------------------------------------------------
def hash_password(pw, salt=None):
    salt = salt or secrets.token_bytes(16)
    dk = hashlib.pbkdf2_hmac("sha256", pw.encode(), salt, 300_000)
    return {"salt": salt.hex(), "hash": dk.hex(), "iter": 300_000}


def verify_hash(stored, pw):
    if not stored or not pw:
        return False
    dk = hashlib.pbkdf2_hmac("sha256", pw.encode(), bytes.fromhex(stored["salt"]), stored["iter"])
    return hmac.compare_digest(dk.hex(), stored["hash"])


def check_password(pw, key="admin_pw"):
    return verify_hash(get_setting(key), pw)


# --- 자료실 비밀번호 -----------------------------------------------------------
# 비밀번호를 맞히면 브라우저에 짧은 기간(FILES_TTL) 쓸 수 있는 쿠키를 준다.
FILES_TTL = 2 * 3600
_files_tokens = {}
_files_lock = threading.Lock()


def grant_files_token(token, file_id=None):
    """기존 토큰이 살아 있으면 권한을 더하고, 없으면 새로 만든다.
    file_id 가 없으면 공통 비밀번호(개별 비밀번호 없는 파일 전체) 권한."""
    t = time.time()
    with _files_lock:
        for k in [k for k, v in _files_tokens.items() if v["exp"] < t]:
            del _files_tokens[k]
        cur = _files_tokens.get(token) if token else None
        if not cur:
            token = secrets.token_urlsafe(32)
            cur = {"exp": 0, "all": False, "files": set()}
            _files_tokens[token] = cur
        cur["exp"] = t + FILES_TTL
        if file_id:
            cur["files"].add(file_id)
        else:
            cur["all"] = True
    return token


def token_allows(token, file_id, has_own_pw):
    if not token:
        return False
    with _files_lock:
        cur = _files_tokens.get(token)
        if not cur or cur["exp"] < time.time():
            return False
        return file_id in cur["files"] if has_own_pw else cur["all"]


def drop_common_grants():
    """공통 비밀번호를 바꾸면 공통 권한만 없앤다."""
    with _files_lock:
        for v in _files_tokens.values():
            v["all"] = False


def drop_file_grants(file_id):
    with _files_lock:
        for v in _files_tokens.values():
            v["files"].discard(file_id)


def new_admin_session():
    token = secrets.token_urlsafe(32)
    with _db_lock, db() as c:
        c.execute("DELETE FROM admin_sessions WHERE expires_at < ?", (time.time(),))
        c.execute("INSERT INTO admin_sessions VALUES (?, ?)", (token, time.time() + SESSION_TTL))
    return token


def valid_admin_session(token):
    if not token:
        return False
    with db() as c:
        row = c.execute("SELECT expires_at FROM admin_sessions WHERE token=?", (token,)).fetchone()
    return bool(row and row["expires_at"] > time.time())


def drop_admin_session(token):
    with _db_lock, db() as c:
        c.execute("DELETE FROM admin_sessions WHERE token=?", (token,))


def rate_limited(bucket, ip, limit, window):
    """window 초 동안 limit 회를 넘으면 True."""
    t = time.time()
    with _rate_lock:
        hits = [h for h in _rate.get((bucket, ip), []) if h > t - window]
        if len(hits) >= limit:
            _rate[(bucket, ip)] = hits
            return True
        hits.append(t)
        _rate[(bucket, ip)] = hits
        return False


# ---------------------------------------------------------------------------
# 입력 검증
# ---------------------------------------------------------------------------
def text(v, maxlen, required=False):
    if v is None:
        v = ""
    if not isinstance(v, str):
        raise ValueError("문자열이 필요합니다.")
    v = v.strip()
    if required and not v:
        raise ValueError("필수 항목이 비어 있습니다.")
    if len(v) > maxlen:
        raise ValueError(f"입력이 너무 깁니다 (최대 {maxlen}자).")
    return v


ICON_RE = re.compile(r"^[a-z0-9-]{1,40}$")


def clean_site(data):
    b = data.get("brand") or {}
    brand = {
        "name": text(b.get("name"), 40) or "DW Tech",
        "statusMode": b.get("statusMode") if b.get("statusMode") in ("online", "busy", "offline") else "online",
        "heroBadge": text(b.get("heroBadge"), 80),
        "heroSubtitle": text(b.get("heroSubtitle"), 400),
        "phone": text(b.get("phone"), 40),
        "kakao": text(b.get("kakao"), 60),
        "hours": text(b.get("hours"), 80),
        "region": text(b.get("region"), 120),
    }
    services = []
    for s in (data.get("services") or [])[:8]:
        icon = s.get("icon") if isinstance(s.get("icon"), str) and ICON_RE.match(s.get("icon")) else "cpu"
        tags = [text(t, 30) for t in (s.get("tags") or [])[:6] if isinstance(t, str) and t.strip()]
        services.append({"icon": icon, "title": text(s.get("title"), 60), "desc": text(s.get("desc"), 300), "tags": tags})
    targets = [text(t, 40) for t in (data.get("targets") or [])[:40] if isinstance(t, str) and t.strip()]
    return {"brand": brand, "services": services, "targets": targets}


def public_files():
    with db() as c:
        rows = c.execute("SELECT id, name, category, size, desc, date, pw FROM files ORDER BY date DESC, rowid DESC").fetchall()
    # 원격지원 프로그램은 접속 코드 입력 후 전용 런처로 받으므로 자료실에는 넣지 않는다.
    out = []
    for r in rows:
        out.append({"id": r["id"], "name": r["name"], "category": r["category"], "size": human_size(r["size"]),
                    "desc": r["desc"], "date": r["date"], "url": f"/api/files/{r['id']}", "ownPw": bool(r["pw"])})
    return out


def human_size(n):
    n = n or 0
    for unit in ("B", "KB", "MB", "GB"):
        if n < 1024 or unit == "GB":
            return f"{n:.0f} {unit}" if unit == "B" else f"{n:.1f} {unit}"
        n /= 1024


def expire_sessions():
    with _db_lock, db() as c:
        c.execute("UPDATE rsessions SET status='만료' WHERE status IN ('대기','접수됨') AND expires_at < ?", (time.time(),))
        c.execute("DELETE FROM rsessions WHERE expires_at < ?", (time.time() - 7 * 86400,))


def session_row(r):
    return {
        "code": r["code"], "memo": r["memo"], "status": r["status"], "rdId": r["rd_id"] or "",
        "rdPw": r["rd_pw"] or "", "clinic": r["clinic"] or "",
        "createdAt": datetime.fromtimestamp(r["created_at"], KST).strftime("%m-%d %H:%M"),
        "submittedAt": datetime.fromtimestamp(r["submitted_at"], KST).strftime("%H:%M") if r["submitted_at"] else "",
        "expiresIn": max(0, int(r["expires_at"] - time.time())),
    }


# ---------------------------------------------------------------------------
# HTTP 처리
# ---------------------------------------------------------------------------
class ApiError(Exception):
    def __init__(self, status, msg):
        super().__init__(msg)
        self.status, self.msg = status, msg


class Handler(BaseHTTPRequestHandler):
    server_version = "DWTech"
    sys_version = ""

    # --- 공통 도우미 -------------------------------------------------------
    def log_message(self, fmt, *args):
        sys.stderr.write("%s %s\n" % (self.client_ip(), fmt % args))

    def client_ip(self):
        return self.headers.get("X-Real-IP") or self.client_address[0]

    def is_https(self):
        return self.headers.get("X-Forwarded-Proto") == "https"

    def cookie(self, name):
        raw = self.headers.get("Cookie", "")
        for part in raw.split(";"):
            k, _, v = part.strip().partition("=")
            if k == name:
                return v
        return None

    def send_json(self, status, obj, extra_headers=None):
        body = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        for k, v in (extra_headers or []):
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def read_json(self):
        n = int(self.headers.get("Content-Length") or 0)
        if n > MAX_JSON:
            raise ApiError(413, "요청이 너무 큽니다.")
        if "application/json" not in (self.headers.get("Content-Type") or ""):
            raise ApiError(415, "JSON 요청이 필요합니다.")
        try:
            data = json.loads(self.rfile.read(n) or b"{}")
        except json.JSONDecodeError:
            raise ApiError(400, "잘못된 요청입니다.")
        if not isinstance(data, dict):
            raise ApiError(400, "잘못된 요청입니다.")
        return data

    def require_admin(self):
        if not valid_admin_session(self.cookie("dwsid")):
            raise ApiError(401, "관리자 로그인이 필요합니다.")
        # CSRF 방지: 변경 요청은 자체 페이지의 fetch 에서만 오는 헤더를 요구
        if self.command != "GET" and self.headers.get("X-DW-Admin") != "1":
            raise ApiError(403, "허용되지 않은 요청입니다.")

    def route(self):
        path = urllib.parse.urlparse(self.path).path
        if not path.startswith("/api/"):
            raise ApiError(404, "없는 주소입니다.")
        return path[4:]  # '/...'

    def dispatch(self, method):
        try:
            p = self.route()
            handler = ROUTES.get((method, p))
            if handler:
                return handler(self)
            for (m, pattern), fn in ROUTE_PATTERNS:
                mt = pattern.match(p)
                if m == method and mt:
                    return fn(self, *mt.groups())
            raise ApiError(404, "없는 주소입니다.")
        except ApiError as e:
            self.send_json(e.status, {"error": e.msg})
        except ValueError as e:
            self.send_json(400, {"error": str(e)})
        except Exception as e:  # noqa: BLE001
            sys.stderr.write(f"ERROR {e!r}\n")
            self.send_json(500, {"error": "서버 오류가 발생했습니다."})

    def do_GET(self):
        self.dispatch("GET")

    def do_POST(self):
        self.dispatch("POST")

    def do_PUT(self):
        self.dispatch("PUT")

    def do_PATCH(self):
        self.dispatch("PATCH")

    def do_DELETE(self):
        self.dispatch("DELETE")


# --- 공개 API ---------------------------------------------------------------
def api_site(h):
    site = get_setting("site", DEFAULT_SITE)
    site["files"] = public_files()
    site["clientUrl"] = CLIENT_URL
    h.send_json(200, site)


def api_ticket_create(h):
    if rate_limited("ticket", h.client_ip(), 8, 3600):
        raise ApiError(429, "접수가 너무 많습니다. 잠시 후 다시 시도하거나 카카오톡으로 연락해 주세요.")
    d = h.read_json()
    ticket = {
        "id": "T-" + now_kst().strftime("%m%d") + "-" + secrets.token_hex(2).upper(),
        "clinic": text(d.get("clinic"), 60, True),
        "dept": text(d.get("dept"), 40),
        "phone": text(d.get("phone"), 40, True),
        "category": text(d.get("category"), 60),
        "desc": text(d.get("desc"), 1000) or "상세 메모 없음",
        "status": "대기중",
        "created_at": now_kst().strftime("%Y-%m-%d %H:%M"),
    }
    with _db_lock, db() as c:
        c.execute("INSERT INTO tickets VALUES (:id,:clinic,:dept,:phone,:category,:desc,:status,:created_at)", ticket)
    h.send_json(201, {"id": ticket["id"]})


CODE_RE = re.compile(r"^\d{6}$")


def _load_code(h, code):
    if rate_limited("code", h.client_ip(), 30, 3600):
        raise ApiError(429, "시도 횟수가 너무 많습니다. 잠시 후 다시 시도해 주세요.")
    if not isinstance(code, str) or not CODE_RE.match(code):
        raise ApiError(400, "6자리 숫자 코드를 입력해 주세요.")
    expire_sessions()
    with db() as c:
        row = c.execute("SELECT * FROM rsessions WHERE code=?", (code,)).fetchone()
    if not row or row["status"] not in ("대기", "접수됨"):
        raise ApiError(404, "유효하지 않거나 만료된 코드입니다. 담당자에게 새 코드를 요청해 주세요.")
    return row


def launcher_available():
    return os.path.isfile(LAUNCHER_FILE) and bool(RD_HOST and RD_KEY and CLIENT_URL)


def api_code_verify(h):
    d = h.read_json()
    row = _load_code(h, d.get("code"))
    h.send_json(200, {"ok": True, "clientUrl": CLIENT_URL,
                      "launcherUrl": f"/api/code/{row['code']}/download" if launcher_available() else ""})


def api_code_status(h):
    """고객 화면이 3초마다 확인: 런처가 연결 준비를 마쳤는지."""
    if rate_limited("status", h.client_ip(), 1500, 3600):
        raise ApiError(429, "잠시 후 다시 시도해 주세요.")
    code = h.read_json().get("code")
    if not isinstance(code, str) or not CODE_RE.match(code):
        raise ApiError(400, "잘못된 코드입니다.")
    expire_sessions()
    with db() as c:
        row = c.execute("SELECT status FROM rsessions WHERE code=?", (code,)).fetchone()
    h.send_json(200, {"status": row["status"] if row else "없음"})


def api_code_download(h, code):
    """코드가 파일 이름에 들어간 전용 실행 프로그램을 내려준다."""
    row = _load_code(h, code)
    if not launcher_available():
        raise ApiError(404, "전용 프로그램이 준비되지 않았습니다. 직접 입력 방식을 이용해 주세요.")
    size = os.path.getsize(LAUNCHER_FILE)
    ascii_name = f"DWTech_Remote_{row['code']}.exe"
    kor_name = urllib.parse.quote(f"DWTech_원격지원_{row['code']}.exe")
    h.send_response(200)
    h.send_header("Content-Type", "application/octet-stream")
    h.send_header("Content-Length", str(size))
    h.send_header("Content-Disposition", f"attachment; filename=\"{ascii_name}\"; filename*=UTF-8''{kor_name}")
    h.send_header("Cache-Control", "no-store")
    h.send_header("X-Content-Type-Options", "nosniff")
    h.end_headers()
    with open(LAUNCHER_FILE, "rb") as f:
        while chunk := f.read(1024 * 256):
            h.wfile.write(chunk)


def api_launcher_config(h):
    if not launcher_available():
        raise ApiError(503, "서버 설정이 아직 준비되지 않았습니다.")
    client_path = os.path.join(DL_DIR, urllib.parse.unquote(CLIENT_URL.rsplit("/", 1)[-1]))
    size = os.path.getsize(client_path) if os.path.isfile(client_path) else 0
    h.send_json(200, {"host": RD_HOST, "key": RD_KEY, "clientUrl": CLIENT_URL, "clientSize": size})


def api_code_launcher(h):
    """전용 프로그램이 고객 PC의 RustDesk ID 를 보고한다 (비밀번호 없음, 고객이 수락 클릭)."""
    d = h.read_json()
    row = _load_code(h, d.get("code"))
    rd_id = re.sub(r"\s+", "", text(d.get("rdId"), 30, True))
    if not RD_ID_RE.match(rd_id):
        raise ApiError(400, "잘못된 ID 입니다.")
    with _db_lock, db() as c:
        c.execute("UPDATE rsessions SET status='접수됨', rd_id=?, rd_pw=NULL, submitted_at=? WHERE code=?",
                  (rd_id, time.time(), row["code"]))
    h.send_json(200, {"ok": True})


RD_ID_RE = re.compile(r"^\d{6,12}$")


def api_code_submit(h):
    d = h.read_json()
    row = _load_code(h, d.get("code"))
    rd_id = re.sub(r"\s+", "", text(d.get("rdId"), 30, True))
    rd_pw = text(d.get("rdPw"), 64, True)
    if not RD_ID_RE.match(rd_id):
        raise ApiError(400, "ID는 프로그램 화면에 보이는 숫자만 입력해 주세요.")
    clinic = text(d.get("clinic"), 60)
    with _db_lock, db() as c:
        c.execute("UPDATE rsessions SET status='접수됨', rd_id=?, rd_pw=?, clinic=?, submitted_at=? WHERE code=?",
                  (rd_id, rd_pw, clinic, time.time(), row["code"]))
    h.send_json(200, {"ok": True})


FILE_ID_RE = re.compile(r"^f[0-9a-f]{12}$")


def file_pw_row(file_id):
    with db() as c:
        return c.execute("SELECT * FROM files WHERE id=?", (file_id,)).fetchone()


def file_unlocked(h, row):
    if valid_admin_session(h.cookie("dwsid")):
        return True
    return token_allows(h.cookie("dwfiles"), row["id"], bool(row["pw"]))


def api_files_unlock(h):
    ip = h.client_ip()
    if rate_limited("files_pw", ip, 10, 900):
        raise ApiError(429, "비밀번호를 너무 많이 틀렸습니다. 15분 후 다시 시도해 주세요.")
    d = h.read_json()
    pw = text(d.get("password"), 100)
    fid = d.get("fileId")
    row = file_pw_row(fid) if isinstance(fid, str) and FILE_ID_RE.match(fid) else None
    if row and row["pw"]:
        # 개별 비밀번호가 걸린 파일: 그 파일 비밀번호로만 열린다
        if not verify_hash(json.loads(row["pw"]), pw):
            raise ApiError(401, "비밀번호가 올바르지 않습니다.")
        grant = row["id"]
    else:
        if not get_setting("files_pw"):
            raise ApiError(503, "자료실 비밀번호가 아직 설정되지 않았습니다. 담당자에게 문의해 주세요.")
        if not check_password(pw, "files_pw"):
            raise ApiError(401, "비밀번호가 올바르지 않습니다.")
        grant = None
    token = grant_files_token(h.cookie("dwfiles"), grant)
    secure = "; Secure" if h.is_https() else ""
    h.send_json(200, {"ok": True, "scope": "file" if grant else "all"},
                [("Set-Cookie", f"dwfiles={token}; Path=/api/files; HttpOnly; SameSite=Strict; Max-Age={FILES_TTL}{secure}")])


def api_files_access(h):
    q = urllib.parse.parse_qs(urllib.parse.urlparse(h.path).query)
    fid = (q.get("id") or [""])[0]
    row = file_pw_row(fid) if FILE_ID_RE.match(fid) else None
    h.send_json(200, {"unlocked": bool(row and file_unlocked(h, row))})


def api_file_download(h, file_id):
    row = file_pw_row(file_id)
    if not row:
        raise ApiError(404, "파일을 찾을 수 없습니다.")
    if not file_unlocked(h, row):
        # 주소를 직접 열었을 때도 비밀번호 없이 받을 수 없게 한다.
        raise ApiError(403, "자료실 비밀번호를 먼저 입력해 주세요.")
    path = os.path.join(FILES_DIR, row["stored"])
    if not os.path.isfile(path):
        raise ApiError(404, "파일을 찾을 수 없습니다.")
    size = os.path.getsize(path)
    quoted = urllib.parse.quote(row["name"])
    h.send_response(200)
    h.send_header("Content-Type", "application/octet-stream")
    h.send_header("Content-Length", str(size))
    h.send_header("Content-Disposition", f"attachment; filename=\"download\"; filename*=UTF-8''{quoted}")
    h.send_header("X-Content-Type-Options", "nosniff")
    h.end_headers()
    with open(path, "rb") as f:
        while chunk := f.read(1024 * 256):
            h.wfile.write(chunk)


# --- 관리자 API -------------------------------------------------------------
def api_login(h):
    ip = h.client_ip()
    if rate_limited("login", ip, 5, 900):
        raise ApiError(429, "로그인 시도가 너무 많습니다. 15분 후 다시 시도해 주세요.")
    d = h.read_json()
    if not get_setting("admin_pw"):
        raise ApiError(503, "관리자 비밀번호가 아직 설정되지 않았습니다. 서버에서 설정해 주세요.")
    if not check_password(text(d.get("password"), 200)):
        raise ApiError(401, "비밀번호가 올바르지 않습니다.")
    token = new_admin_session()
    secure = "; Secure" if h.is_https() else ""
    h.send_json(200, {"ok": True}, [("Set-Cookie", f"dwsid={token}; Path=/api/; HttpOnly; SameSite=Strict; Max-Age={SESSION_TTL}{secure}")])


def api_logout(h):
    drop_admin_session(h.cookie("dwsid"))
    h.send_json(200, {"ok": True}, [("Set-Cookie", "dwsid=; Path=/api/; HttpOnly; SameSite=Strict; Max-Age=0")])


def api_me(h):
    h.send_json(200, {"admin": valid_admin_session(h.cookie("dwsid"))})


def api_admin_data(h):
    h.require_admin()
    expire_sessions()
    with db() as c:
        tickets = [dict(r) for r in c.execute("SELECT * FROM tickets ORDER BY created_at DESC, rowid DESC")]
        sessions = [session_row(r) for r in c.execute("SELECT * FROM rsessions ORDER BY created_at DESC LIMIT 50")]
        files = [{"id": r["id"], "name": r["name"], "category": r["category"], "size": human_size(r["size"]),
                  "desc": r["desc"], "date": r["date"], "ownPw": bool(r["pw"])}
                 for r in c.execute("SELECT * FROM files ORDER BY date DESC, rowid DESC")]
    for t in tickets:
        t["createdAt"] = t.pop("created_at")
    h.send_json(200, {"site": get_setting("site", DEFAULT_SITE), "tickets": tickets, "sessions": sessions,
                      "files": files, "clientUrl": CLIENT_URL, "filesPwSet": bool(get_setting("files_pw"))})


def api_files_password(h):
    h.require_admin()
    d = h.read_json()
    pw = d.get("password")
    if not isinstance(pw, str) or not (4 <= len(pw) <= 100) or pw != pw.strip():
        raise ApiError(400, "자료실 비밀번호는 앞뒤 공백 없이 4~100자로 정해 주세요.")
    set_setting("files_pw", hash_password(pw))
    drop_common_grants()  # 바꾸면 기존에 열어 둔 브라우저도 다시 입력해야 함
    h.send_json(200, {"ok": True})


def api_file_password(h, fid):
    """파일별 비밀번호 설정. 빈 값이면 개별 비밀번호를 없애고 공통 비밀번호를 쓴다."""
    h.require_admin()
    d = h.read_json()
    pw = d.get("password")
    if not isinstance(pw, str) or len(pw) > 100 or pw != pw.strip() or (pw and len(pw) < 4):
        raise ApiError(400, "파일 비밀번호는 앞뒤 공백 없이 4~100자로 정해 주세요.")
    if not file_pw_row(fid):
        raise ApiError(404, "파일을 찾을 수 없습니다.")
    value = json.dumps(hash_password(pw)) if pw else None
    with _db_lock, db() as c:
        c.execute("UPDATE files SET pw=? WHERE id=?", (value, fid))
    drop_file_grants(fid)
    h.send_json(200, {"ok": True})


def api_site_update(h):
    h.require_admin()
    set_setting("site", clean_site(h.read_json()))
    h.send_json(200, {"ok": True})


def api_ticket_update(h, tid):
    h.require_admin()
    status = h.read_json().get("status")
    if status not in TICKET_STATUSES:
        raise ApiError(400, "잘못된 상태입니다.")
    with _db_lock, db() as c:
        c.execute("UPDATE tickets SET status=? WHERE id=?", (status, tid))
    h.send_json(200, {"ok": True})


def api_ticket_delete(h, tid):
    h.require_admin()
    with _db_lock, db() as c:
        c.execute("DELETE FROM tickets WHERE id=?", (tid,))
    h.send_json(200, {"ok": True})


def api_session_create(h):
    h.require_admin()
    memo = text(h.read_json().get("memo"), 60)
    expire_sessions()
    with _db_lock, db() as c:
        for _ in range(50):
            code = f"{secrets.randbelow(1_000_000):06d}"
            if not c.execute("SELECT 1 FROM rsessions WHERE code=?", (code,)).fetchone():
                break
        t = time.time()
        c.execute("INSERT INTO rsessions VALUES (?,?,?,?,?,?,?,?,?)", (code, memo, "대기", None, None, None, t, None, t + CODE_TTL))
    h.send_json(201, {"code": code})


def api_session_update(h, code):
    h.require_admin()
    status = h.read_json().get("status")
    if status not in ("완료",):
        raise ApiError(400, "잘못된 상태입니다.")
    with _db_lock, db() as c:
        # 완료 처리하면 원격 비밀번호는 지운다 (보관할 필요 없음)
        c.execute("UPDATE rsessions SET status='완료', rd_pw=NULL WHERE code=?", (code,))
    h.send_json(200, {"ok": True})


def api_session_delete(h, code):
    h.require_admin()
    with _db_lock, db() as c:
        c.execute("DELETE FROM rsessions WHERE code=?", (code,))
    h.send_json(200, {"ok": True})


def api_file_upload(h):
    h.require_admin()
    q = urllib.parse.parse_qs(urllib.parse.urlparse(h.path).query)
    name = text((q.get("name") or [""])[0], 120, True)
    name = os.path.basename(name.replace("\\", "/"))
    category = text((q.get("category") or ["원격접속"])[0], 30)
    desc = text((q.get("desc") or [""])[0], 200)
    n = int(h.headers.get("Content-Length") or 0)
    if n <= 0:
        raise ApiError(400, "파일이 비어 있습니다.")
    if n > MAX_UPLOAD:
        raise ApiError(413, "파일이 너무 큽니다 (최대 300MB).")
    fid = "f" + secrets.token_hex(6)
    stored = fid + ".bin"
    tmp = os.path.join(FILES_DIR, stored + ".part")
    remaining = n
    with open(tmp, "wb") as f:
        while remaining > 0:
            chunk = h.rfile.read(min(remaining, 1024 * 256))
            if not chunk:
                break
            f.write(chunk)
            remaining -= len(chunk)
    if remaining:
        os.remove(tmp)
        raise ApiError(400, "업로드가 중간에 끊겼습니다.")
    os.replace(tmp, os.path.join(FILES_DIR, stored))
    with _db_lock, db() as c:
        c.execute("INSERT INTO files (id, name, category, size, desc, date, stored) VALUES (?,?,?,?,?,?,?)",
                  (fid, name, category, n, desc, now_kst().strftime("%Y-%m-%d"), stored))
    h.send_json(201, {"id": fid})


def api_file_delete(h, fid):
    h.require_admin()
    drop_file_grants(fid)
    with _db_lock, db() as c:
        row = c.execute("SELECT stored FROM files WHERE id=?", (fid,)).fetchone()
        c.execute("DELETE FROM files WHERE id=?", (fid,))
    if row:
        try:
            os.remove(os.path.join(FILES_DIR, row["stored"]))
        except FileNotFoundError:
            pass
    h.send_json(200, {"ok": True})


ROUTES = {
    ("GET", "/site"): api_site,
    ("POST", "/tickets"): api_ticket_create,
    ("POST", "/code/verify"): api_code_verify,
    ("POST", "/code/submit"): api_code_submit,
    ("POST", "/code/status"): api_code_status,
    ("POST", "/code/launcher"): api_code_launcher,
    ("GET", "/launcher/config"): api_launcher_config,
    ("POST", "/admin/login"): api_login,
    ("POST", "/admin/logout"): api_logout,
    ("GET", "/admin/me"): api_me,
    ("GET", "/admin/data"): api_admin_data,
    ("PUT", "/admin/site"): api_site_update,
    ("POST", "/admin/sessions"): api_session_create,
    ("POST", "/admin/files"): api_file_upload,
    ("POST", "/files/unlock"): api_files_unlock,
    ("GET", "/files/access"): api_files_access,
    ("PUT", "/admin/files-password"): api_files_password,
}
ROUTE_PATTERNS = [
    (("GET", re.compile(r"^/files/(f[0-9a-f]{12})$")), api_file_download),
    (("GET", re.compile(r"^/code/(\d{6})/download$")), api_code_download),
    (("PATCH", re.compile(r"^/admin/tickets/([A-Za-z0-9-]{1,30})$")), api_ticket_update),
    (("DELETE", re.compile(r"^/admin/tickets/([A-Za-z0-9-]{1,30})$")), api_ticket_delete),
    (("PATCH", re.compile(r"^/admin/sessions/(\d{6})$")), api_session_update),
    (("DELETE", re.compile(r"^/admin/sessions/(\d{6})$")), api_session_delete),
    (("DELETE", re.compile(r"^/admin/files/(f[0-9a-f]{12})$")), api_file_delete),
    (("PUT", re.compile(r"^/admin/files/(f[0-9a-f]{12})/password$")), api_file_password),
]


# ---------------------------------------------------------------------------
# 명령
# ---------------------------------------------------------------------------
def cmd_setpass():
    init_db()
    print("DW Tech 관리자 비밀번호를 설정합니다. (입력해도 화면에 표시되지 않습니다)")
    while True:
        p1 = getpass.getpass("새 비밀번호 (8자 이상): ")
        if len(p1) < 8:
            print("8자 이상으로 입력해 주세요.")
            continue
        p2 = getpass.getpass("한 번 더 입력: ")
        if p1 != p2:
            print("두 비밀번호가 다릅니다. 다시 입력해 주세요.")
            continue
        break
    set_setting("admin_pw", hash_password(p1))
    with _db_lock, db() as c:
        c.execute("DELETE FROM admin_sessions")  # 기존 로그인 모두 해제
    print("관리자 비밀번호가 설정되었습니다.")


def cmd_serve():
    init_db()
    srv = ThreadingHTTPServer((HOST, PORT), Handler)
    srv.daemon_threads = True
    print(f"DW Tech API listening on {HOST}:{PORT}", flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else "serve"
    {"serve": cmd_serve, "setpass": cmd_setpass}.get(cmd, cmd_serve)()
