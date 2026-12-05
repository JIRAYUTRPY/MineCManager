# ติดตั้งและอัปเดต MineCManager จาก GitHub Releases

ใช้ `setup.py` ไฟล์เดียวสำหรับเครื่อง Panel และเครื่องเกมแยก VM สคริปต์ทำงานบน Ubuntu 24.04/26.04 ที่มี systemd, Python 3.11 ขึ้นไป, OpenSSL และ OpenSSH รองรับ Linux amd64 และ arm64 ใช้แพ็กเกจที่ build จาก GitHub Releases ของ `JIRAYUTRPY/MineCManager`

## 1. ติดตั้งบน Panel VM

หลังมี stable release แรก ดาวน์โหลด installer จากหน้า Releases ตัวอย่างด้านล่างตรวจ digest ของ installer จาก GitHub ก่อนเรียก sudo รันจากโฟลเดอร์ที่บัญชีคุณเป็นเจ้าของ

```bash
set -e
api=https://api.github.com/repos/JIRAYUTRPY/MineCManager/releases/latest
read -r url digest < <(curl -fsSL "$api" | python3 -c '
import json, re, sys
r = json.load(sys.stdin)
assets = [a for a in r["assets"] if a["name"] == "setup.py" and a["state"] == "uploaded"]
if r["draft"] or r["prerelease"] or len(assets) != 1:
    sys.exit("Release %s is missing a published setup.py. Check Actions → Release." % r["tag_name"])
a = assets[0]
if not re.fullmatch(r"sha256:[0-9a-f]{64}", a.get("digest") or ""):
    sys.exit("GitHub did not return a SHA-256 digest for setup.py")
print(a["browser_download_url"], a["digest"][7:])')
curl -fL "$url" -o setup.py
printf '%s  setup.py\n' "$digest" | sha256sum -c -
sudo python3 setup.py panel
```

Panel ฟังที่ `127.0.0.1:9080` อ่าน bootstrap key บนเครื่องด้วย `sudo cat /var/lib/mcm-managed-panel/admin-key.txt` เปิดผ่าน reverse proxy HTTPS เดิม หรือใช้ SSH tunnel จากคอมที่เปิด browser

```bash
ssh -L 9080:127.0.0.1:9080 ops@panel-vm
```

เปิด `http://127.0.0.1:9080/setup` กรอก bootstrap key ตั้งชื่อและรหัสผ่านผู้ดูแลครั้งแรก จากนั้นเข้า `/fleet` เพื่อเพิ่ม game VM ผ่าน SSH แล้วติดตั้ง **Paper 1.21.11** ด้วย Server ID ที่ต้องการ เช่น `survival` หากมี Paper รุ่นนี้ที่สร้างจาก Fleet อยู่แล้วให้ใช้ ID เดิม ขั้นตอนติดตั้งเกมและ EULA อยู่ใน [คู่มือ Fleet](install-panel-th.md)

## 2. จับคู่ VM เกม

บน Panel VM ให้ยืนยัน SSH host key ของเครื่องเกมกับ provider console และเตรียม OpenSSH alias ของผู้ดูแลให้ root บนเครื่อง Panel ใช้งานได้ ตัวอย่างนี้ใช้ alias `game-vm` ที่ล็อกอินด้วย key และใช้ `sudo -n` ได้ กำหนด private IP ที่ Panel ติดต่อเครื่องเกมได้จริง อนุญาต TCP 9081 จาก Panel VM ถึง game VM ส่วน Paper bridge ใช้ loopback 9082

```bash
sudo python3 /opt/minecmanager/current/setup.py pair survival 10.20.0.15 --ssh game-vm
```

คำสั่งนี้สร้าง CA/client certificate บน Panel, ส่ง server certificate และ Agent token ผ่าน SSH, ติดตั้ง Agent กับ bridge JAR บนเครื่องเกม จากนั้นลงทะเบียน node `survival` ผ่าน Panel API ถ้า key เริ่มต้นถูก revoke แล้ว ระบุ `--admin-key-file /path/to/private-admin-key` ที่มี `admin:nodes` การจับคู่ครั้งแรกรีสตาร์ต Panel เพื่อโหลด node token และรีสตาร์ตเกมถ้าเดิมเปิดอยู่ วางแผนช่วงที่ไม่มี Fleet job ทำงาน

ถ้าใช้ SSH key คนละชุดกับเครื่อง Panel ให้รัน `pair survival 10.20.0.15` โดยละ `--ssh` แล้วส่งไฟล์ `pair.json` ที่แสดงและ `setup.py` ให้ผู้ดูแล VM เกมผ่านช่องทางส่วนตัว บน game VM รัน `sudo python3 setup.py game /root/pair.json` เก็บ enrollment bundle สิทธิ์ 0600 เพราะมี private key และ token การรันติดตั้งซ้ำด้วย role/ID เดิมจะคืนสถานะปัจจุบัน

ล็อกอินแล้วเข้า `/nodes/players` เลือก **survival → ผู้เล่นออนไลน์** ด้วยบัญชีที่มี `nodes:read` และ `players:read` ผล `[]` หมายถึงถึง Paper แล้วและขณะนั้นไม่มีใครออนไลน์ ตัว bridge ใช้พอร์ตตายตัว จึงจับคู่ Paper ได้หนึ่ง instance ต่อ game VM ผ่านวิธีนี้ ไฟล์โลกและ backup ของ Fleet ยังจัดการผ่าน `/fleet`

## 3. ตรวจและอัปเดต

เปิด **อัปเดตระบบ** ที่ `/fleet/updates` ด้วยสิทธิ์ `admin:fleet` เลือก Panel หรือชื่อ node แล้วกด **ตรวจ GitHub Releases** หน้าเว็บแสดงเวอร์ชันที่ติดตั้ง เวอร์ชัน Latest เวลาเช็กล่าสุด และผลของงาน ปุ่ม **อัปเดต** ใช้ได้เมื่อมีเวอร์ชันใหม่กว่า Timer บนแต่ละ VM ตรวจทุก 6 ชั่วโมงโดยมีเวลาสุ่มเพิ่มสูงสุด 15 นาที การติดตั้งเกิดขึ้นเมื่อผู้ดูแลกดปุ่ม

ตัวตรวจอ่าน `/releases/latest` ของ repo นี้และรับ stable release ที่เผยแพร่แล้ว รองรับทั้ง `1.2.3` และ `v1.2.3` ซึ่งมีเลขรุ่นเท่ากัน ปุ่มอัปเดตเปิดเมื่อเลขรุ่นใหม่กว่าและ GitHub แสดงไฟล์ที่เครื่องนั้นต้องใช้พร้อม digest แล้ว ก่อนติดตั้ง worker ตรวจ tag เดิมอีกครั้งและตรวจเนื้อหาไฟล์กับ GitHub digest และ `SHA256SUMS` ก่อนหยุด service

### เมื่อปุ่มอัปเดตใช้ไม่ได้

| สิ่งที่เห็น | ตรวจตรงไหน | วิธีดำเนินการ |
|---|---|---|
| หน้า Release มีเพียง Source code (zip/tar.gz) หรือข้อความ `needs one uploaded SHA256SUMS` | GitHub Actions → Release ของ tag นั้น | รอ job `publish` หรือตรวจ job แรกที่ล้มเหลว แล้วกด **ตรวจ GitHub Releases** อีกครั้ง |
| `Expected a stable release tag such as v1.2.3` | เครื่องใช้ตัวอัปเดตก่อนรองรับเลขรุ่นที่ไม่มี `v` | ออก stable release ที่ขึ้นต้นด้วย `v` พร้อมไฟล์ครบ เพื่อให้เครื่องรุ่นเดิมอัปเดตข้ามมาได้ |
| Installed และ GitHub Latest มีเลขเวอร์ชันเท่ากัน | ดูค่า `installed` และ `latest` | เครื่องอยู่ที่รุ่นนั้นแล้ว จะอัปเดตได้เมื่อมีเลขรุ่นสูงกว่า |
| HTTP 503 หรือข้อความเรื่อง updater socket | บน VM เป้าหมายรัน `systemctl status mcm-release.socket` | ถ้าติดตั้งด้วย `setup.py` ให้ตรวจ unit และสิทธิ์ socket ส่วน Panel แบบ Compose อัปเดตตัวเองด้วย Compose ตามหัวข้อด้านล่าง |

ดูสิ่งที่ Panel เห็นได้ด้วย `sudo python3 /opt/minecmanager/current/setup.py check` บน VM ที่ติดตั้งแบบ managed และดูรายการไฟล์สาธารณะด้วย `curl -fsS https://api.github.com/repos/JIRAYUTRPY/MineCManager/releases/latest | jq '{tag_name, assets: [.assets[].name]}'`

การอัปเดต Panel รีสตาร์ตเฉพาะ Panel ควรรอให้ Fleet job ที่กำลังทำงานเสร็จก่อน เพราะงานที่ถูกขัดจังหวะระหว่างรีสตาร์ตจะมีสถานะ interrupted การอัปเดต VM เกมใช้ lock เดียวกับ Fleet หากกำลัง backup หรือ restore ให้รอ job นั้นจบแล้วกดอัปเดตอีกครั้ง ตัวอัปเดตเปลี่ยน Agent กับ bridge พร้อมกัน เกมที่เปิดอยู่จะเริ่มกลับและตรวจ bridge หลังอัปเดต เกมที่ปิดอยู่จะคงสถานะปิด ขณะ service รีสตาร์ตหน้าเว็บอาจขาดการติดต่อชั่วคราว กด **โหลดสถานะ** เพื่อตรวจผลได้อีกครั้ง เมื่อ health check ไม่ผ่าน worker สลับกลับ binary/JAR รุ่นเดิมและบันทึกผล ถ้าไฟดับระหว่างสลับรุ่น worker จะกู้รุ่นก่อนหน้าเมื่อเครื่องเริ่มใหม่

| ตำแหน่ง | เนื้อหา |
|---|---|
| `/opt/minecmanager/releases/<tag>` และ `current` | โปรแกรม, bridge และ installer แต่ละรุ่น |
| `/etc/mcm-managed` | CA, TLS, node token และการจับคู่ ควรสำรองแบบเข้ารหัส |
| `/var/lib/mcm-managed-panel` | config, API keys, SQLite บัญชีผู้ใช้, audit, Fleet vault และ vault key |
| `/var/lib/mcm-release` | สถานะการตรวจและงานอัปเดต |
| `/srv/minecmanager/<id>` | world, plugins และ config ของเกม |

ดู log ด้วย `sudo journalctl -u mcm-release-apply -u mcm-release-check` และอ่านสถานะด้วย `sudo python3 /opt/minecmanager/current/setup.py status` กรณี `rollback_failed` ให้แก้เหตุใน log สำรอง state และตรวจ unit/พื้นที่ดิสก์ แล้วใช้ `sudo python3 /opt/minecmanager/current/setup.py recover` เพื่อกู้ release ก่อนหน้าอีกครั้ง ใบรับรองเครื่องมีอายุ 825 วัน เก็บ CA และวางแผนต่ออายุผ่านกระบวนการจัดการ certificate ของระบบ

### เครื่องที่ติดตั้งด้วย Compose หรือ systemd เดิม

เลือก VM ใหม่สำหรับการติดตั้งแบบ managed หรือย้ายใน maintenance window ตัว installer ตรวจ service/port ที่มีเจ้าของอยู่และหยุดก่อนติดตั้ง สำหรับ Compose เดิม ให้หยุด Panel เดิม สำรอง named volume ทั้งชุดก่อนย้าย คัดลอก `panel.json`, `fleet.vault`, `vault.key`, `audit.jsonl`, `admin-key.txt` และ `accounts.sqlite3` (ถ้าเปิดใช้บัญชีแล้ว) จาก `/data` มาไว้ใน `/var/lib/mcm-managed-panel` และให้ user `mcm-panel` เป็นเจ้าของไฟล์ด้วยสิทธิ์ 0600 ถ้ามี node เดิม ให้ตั้ง env ของ token และ path ของ CA/client certificate ใน `/etc/mcm-managed/panel-local.env` (root:root, 0600) ก่อนเริ่ม service กรณีใช้หลาย CA ให้จัด trust bundle และ client certificate ที่ทุก Agent ยอมรับ มีเพียง instance เดียวที่ควรเขียนข้อมูลชุดนี้ การย้ายจาก agent/manual bridge เดิมให้สำรอง service, secret และ JAR เดิมก่อน เครื่องที่ใช้ Compose ต่อยังใช้ UI และจัดการ node แบบ managed ได้ ปุ่มอัปเดตตัว Panel เองต้องมี managed updater บน host

## 4. ออก release

### อัตโนมัติ (ค่าเริ่มต้น)

ทุกครั้งที่ merge PR เข้า `main` workflow **Auto tag** จะสร้าง tag รุ่นถัดไปให้ แล้วสั่ง workflow **Release** และ **Panel image** ต่อ เลือกวิธีขยับเลขรุ่นได้ด้วย label บน PR:

| label บน PR | ตัวอย่าง |
|---|---|
| ไม่ใส่ | minor: `v0.1.0` → `v0.2.0` |
| `release:patch` | `v0.1.0` → `v0.1.1` |
| `release:major` | `v0.1.0` → `v1.0.0` |
| `release:skip` | ไม่ออกรุ่น |

รุ่นแรกจะเป็น `v0.1.0` (ต่อจาก tag เดิม `0.0.1`) tag ที่ GitHub Actions push เองจะไม่ไปเรียก workflow อื่น Auto tag จึงสั่ง Release และ Panel image ผ่าน `workflow_dispatch` ให้

### สร้าง tag เอง


หลัง merge ให้สร้าง tag จาก commit ที่ต้องการ release แนะนำให้ใช้รูปแบบ `vX.Y.Z` เพื่อให้ตัวอัปเดตรุ่นเดิมอ่านได้ ตัวอย่างสำหรับรุ่น `v0.4.0`

```bash
git switch main
git pull --ff-only
git tag -a v0.4.0 -m 'MineCManager v0.4.0'
git push origin v0.4.0
```

workflow **Release** build Panel และ Agent สำหรับ amd64/arm64, build Paper bridge ด้วย Java 21 และทดสอบ install/update/rollback ด้วย systemd บน Ubuntu สำหรับ tag ที่ push จาก Git ตัว workflow สร้าง draft แนบไฟล์ครบ แล้ว publish สำหรับ repo ที่เปิด immutable releases ให้ใช้วิธี push tag นี้

ผู้ดูแลสามารถเลือก **Releases → Draft a new release → Publish release** ด้วย tag เช่น `0.1.0` หรือ `v0.1.0` ได้เช่นกัน เมื่อ repo อนุญาตให้เพิ่มไฟล์ลง release ที่เผยแพร่แล้ว CI จะเติมไฟล์ที่ขาด แนบ `SHA256SUMS` เป็นไฟล์สุดท้าย และตรวจ digest บน GitHub ก่อนจบงาน หากไฟล์เดิมต่างจากที่ build ให้ใช้เลขรุ่นใหม่

### Docker image ของ Panel

tag `vX.Y.Z` ทุกตัวจะรัน workflow **Panel image** ซึ่ง build image ของ Panel สำหรับ amd64 และ arm64 แล้ว push ไป GitHub Container Registry ตัวอย่างสำหรับ `v0.1.0`:

| tag ของ image | ชี้ไปที่ |
|---|---|
| `ghcr.io/jirayutrpy/minecmanager-panel:0.1.0` | รุ่นนี้ ไม่เปลี่ยนอีก |
| `ghcr.io/jirayutrpy/minecmanager-panel:0.1` | patch ล่าสุดของ 0.1 (เช่น 0.1.1 เมื่อออก) |
| `ghcr.io/jirayutrpy/minecmanager-panel:latest` | release ล่าสุดเสมอ |

ข้อควรรู้:
- **pre-release** (เช่น `v0.2.0-rc.1`) ได้เฉพาะ tag ของตัวเอง และไม่ย้าย `latest`
- **binary มีเลขรุ่น:** ทั้ง Panel และ agent ที่ฝังใน image มีเลขรุ่นอยู่ในตัว ทำให้หน้าเครื่อง VM แสดงเวอร์ชันของ agent ได้
- **image ใหม่เป็น private:** ครั้งแรกที่ push แล้ว ให้ตั้ง package `minecmanager-panel` เป็น Public ที่ GitHub → Packages ถ้าต้องการให้ pull ได้โดยไม่ต้อง login

ใช้ image แทนการ build เองด้วยคำสั่ง:

```bash
docker compose -f compose.yaml -f compose.image.yaml up -d
```

- ไม่ตั้งอะไร: ใช้ `latest`
- ตั้ง `MCM_VERSION=0.1.0` ใน `.env`: ล็อกไว้ที่รุ่นนั้น
- อัปเดต: รันคำสั่งเดิม ระบบจะ pull image ใหม่ให้เสมอ ข้อมูลใน volume `panel-data` ยังอยู่เหมือนเดิม

เมื่อ CI ผ่าน หน้า Assets ควรมีไฟล์แนบ 7 ไฟล์ ได้แก่ `setup.py`, `SHA256SUMS`, `MineCManagerBridge.jar` และ binary `mcm-{panel,agent}-linux-{amd64,arm64}` ทั้งสี่ไฟล์ การ merge PR จะตรวจชุดติดตั้ง ส่วนการเผยแพร่เกิดจาก tag หรือ Release ใหม่ การแก้ workflow มีผลกับรุ่นที่สร้างจาก commit ที่รวมการแก้ไขแล้ว

สำหรับ Panel แบบ Compose ที่ build จาก repo นี้ เมื่อเลือก **Panel** หน้าอัปเดตจะมีลิงก์ไป GitHub Latest และคำสั่งสำหรับโฮสต์ เลือก tag ที่เผยแพร่แล้วจากหน้า Releases แล้วรันจากไดเรกทอรี Compose เดิม ตัวอย่างสำหรับ `0.0.1`

```bash
git fetch origin tag 0.0.1
git switch --detach refs/tags/0.0.1
docker compose up -d --build panel
```

หากตอนติดตั้งใช้ `docker compose -p` ให้ใช้ project name เดิมเพื่อใช้ volume เดิม วิธีนี้ build จาก source ของ tag จึงใช้ได้แม้รุ่นนั้นมีเพียง source archive ส่วนเครื่องเกมที่จับคู่และติดตั้ง updater ด้วย `setup.py` ยังกดอัปเดตจาก Panel ได้ คู่มือติดตั้งที่ใช้ `setup.py panel` จะติดตั้ง updater และ socket ให้บน Panel VM

## ดูเวอร์ชันที่รันอยู่

- **ท้ายแถบเมนูซ้ายของ Panel:** แสดงเวอร์ชันและ commit ที่รันอยู่ เช่น `MineCManager v0.5.1 · 702a194` ถ้าเป็น build สำหรับพัฒนาจะแสดง `dev` และบรรทัดแรกของ log ตอน Panel เริ่มก็บอกค่าเดียวกัน
- **หน้าเครื่อง VM และหน้าภาพรวม:** ถ้า VM agent เป็นคนละเวอร์ชันกับ Panel จะขึ้น ⚠ ให้กด **ติดตั้ง Agent ใหม่ / อัปเดต** เพราะฟีเจอร์ฝั่ง VM ใหม่ๆ (เช่น RCON, whitelist, rank) ต้องใช้ agent เวอร์ชันเดียวกับ Panel
