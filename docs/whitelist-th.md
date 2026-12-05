# ตั้งค่า server, EULA, Whitelist และ RCON

ใช้กับ server ที่ติดตั้งผ่าน **Fleet → ติดตั้ง Minecraft** ทุกอย่างทำผ่าน VM agent จึงต้องอัปเดต agent ของ VM ให้เป็นเวอร์ชันล่าสุดก่อน (หน้าเครื่อง VM → **ติดตั้ง Agent ใหม่ / อัปเดต**)

## ตั้งค่า server และ EULA

ในตาราง server กด **จัดการ → ตั้งค่า server / EULA…** จะได้ฟอร์มแทนการแก้ไฟล์ข้อความ:
- **EULA:** ยอมรับหรือยกเลิก ถ้ายกเลิก server จะเริ่มไม่ได้จนกว่าจะยอมรับอีกครั้ง
- **server.properties:** MOTD, ผู้เล่นสูงสุด, ความยาก, โหมดเริ่มต้น, view/simulation distance, spawn protection, seed, online-mode, whitelist, enforce-whitelist, PvP, การบิน, Nether, hardcore, force-gamemode และ command block

ระบบตรวจชนิดและช่วงค่าทุกช่อง และแก้เฉพาะบรรทัดที่เปลี่ยน (คอมเมนต์และลำดับเดิมยังอยู่) พอร์ตและ RCON จัดการโดย Panel จึงแก้จากฟอร์มไม่ได้ ค่าส่วนใหญ่มีผลหลัง restart ยกเว้นการเปิด/ปิด whitelist ซึ่งมีผลทันที

## Whitelist

เปิด **Minecraft → Whitelist** (หรือ **จัดการ → Whitelist…** ในตาราง server) แล้วพิมพ์ชื่อผู้เล่นหรือ UUID ได้ทีละหลายคน

- **บัญชีแท้เท่านั้น:** Panel ตรวจทุกชื่อหรือ UUID กับ Mojang ก่อน ถ้าไม่พบบัญชี Minecraft Java จะไม่เพิ่มเลยสักคน และเก็บชื่อตามที่ Mojang บอก (UUID คือตัวตนจริง ชื่อเปลี่ยนได้)
- **มีผลทันที:** Panel สั่ง `whitelist reload` ผ่าน RCON ทุกครั้งที่เพิ่มหรือลบ ถ้าเปิด enforce-whitelist ผู้เล่นที่ถูกลบและออนไลน์อยู่จะโดนเตะ
- **online-mode:** ควรเปิดไว้ ถ้าปิด ใครก็ตั้งชื่อเลียนแบบผู้เล่นใน whitelist เข้ามาได้

### RCON

Panel เปิด RCON ให้เองตั้งแต่ติดตั้ง (server เก่าเปิดตอนใช้ฟอร์มหรือ whitelist ครั้งแรก แล้วต้อง restart 1 ครั้ง):
- รหัสผ่านสุ่ม 43 ตัวอักษร เก็บใน server.properties และไม่แสดงในหน้า **ไฟล์ Config** (แสดงเป็น `********` และบันทึกแล้วรหัสเดิมยังอยู่)
- Panel ต่อ RCON ทาง `127.0.0.1` เท่านั้น
- Minecraft เปิดพอร์ต RCON บนทุก interface จึงมี systemd drop-in เพิ่มกฎ `iptables`/`ip6tables` ปิดพอร์ตนี้จากภายนอกทุกครั้งก่อน server เริ่ม ถ้า VM ไม่มี iptables ให้ปิดพอร์ต RCON (เกม port + 10000) ใน firewall ของ cloud เอง

## หน้า ไฟล์ Config

**Minecraft → ไฟล์ Config** เปิด `server.properties` และ `eula.txt` เป็นฟอร์มเอง (แบ่งหมวด ช่องเป็น checkbox, ตัวเลข หรือตัวเลือกตามชนิดค่า) ค่าที่ระบบไม่รู้จักอยู่ใน "ค่าอื่นๆ" และกด **แก้แบบข้อความ** เพื่อแก้ทั้งไฟล์ได้ ค่า RCON แก้จากหน้านี้ไม่ได้ บันทึกได้เมื่อ server หยุดอยู่ (ถ้า server รันอยู่ให้ใช้ **จัดการ → ตั้งค่า server / EULA**)

## คอนโซล RCON

**Minecraft → คอนโซล RCON** (หรือ **จัดการ → คอนโซล RCON…**) ส่งคำสั่งเข้า server ที่รันอยู่และแสดงผลตอบกลับ:
- มีปุ่มคำสั่งที่ใช้บ่อย (`list`, `whitelist list`, `save-all`, เวลาในเกม, `say`) และกด ↑/↓ เรียกคำสั่งก่อนหน้า
- ต้องมี scope `rcon:execute` (บทบาท `admin` มีอยู่แล้ว ส่วนบทบาทอื่นต้องเพิ่มเอง เพราะคำสั่งอย่าง `op` และ `stop` มีผลกับทั้ง server)
- audit บันทึกเฉพาะชื่อคำสั่ง (เช่น `say`) ไม่บันทึกข้อความต่อท้าย

## สร้าง API key

หน้า **ผู้ดูแล → API keys** เป็นฟอร์ม:
- **สิทธิ์:** ติ๊กเลือก scope ตามหมวด พร้อมคำอธิบาย
- **Node:** เลือก "ทุก node" หรือติ๊กเฉพาะ server ที่ key ใช้ได้ (scope ผู้ดูแล `admin:*` จำกัด node ไม่ได้)
- **คำสั่ง RCON:** เมื่อเลือก `rcon:execute` จะกำหนดได้ว่า key ส่งคำสั่งอะไรได้บ้าง เช่น `list, say, whitelist` (เทียบกับคำแรกของคำสั่ง) หรือติ๊ก "ทุกคำสั่ง"
- **หมดอายุ:** เลือกวันเวลาได้ (ไม่บังคับ)

token แสดงครั้งเดียวหลังสร้างพร้อมปุ่มคัดลอก ตารางด้านบนแสดง key ทั้งหมด พร้อม scope, node, คำสั่ง RCON, วันหมดอายุ และปุ่มยกเลิก

## Open API สำหรับบอทหรือหน้าสมัคร

1. ไปที่ **ผู้ดูแล → API keys** สร้าง key ที่มี scope `whitelist:write` (และ `whitelist:read` ถ้าจะอ่านรายการ) ถ้าต้องการให้ใช้ได้เฉพาะบาง server ให้ใส่ node เช่น `game-survival`
2. เรียก API ด้วย node ID ซึ่งเป็น `<VM>-<server>` (ดูได้ในหน้า Whitelist)

```bash
# เพิ่ม (ชื่อหรือ UUID ได้ทีละ 1-100 คน)
curl -X POST https://panel.example.com/v1/nodes/game-survival/whitelist \
  -H "Authorization: Bearer $MCM_KEY" -H "Content-Type: application/json" \
  -d '{"players": ["Notch"]}'

# อ่านรายการ
curl https://panel.example.com/v1/nodes/game-survival/whitelist -H "Authorization: Bearer $MCM_KEY"

# ลบ
curl -X DELETE https://panel.example.com/v1/nodes/game-survival/whitelist/Notch -H "Authorization: Bearer $MCM_KEY"
```

```bash
# ส่งคำสั่ง RCON (key ต้องมี rcon:execute และคำสั่งต้องอยู่ใน rcon_commands ของ key)
curl -X POST https://panel.example.com/v1/nodes/game-survival/rcon \
  -H "Authorization: Bearer $MCM_KEY" -H "Content-Type: application/json" \
  -d '{"command": "say สวัสดีทุกคน"}'
# → {"command": "say สวัสดีทุกคน", "output": ""}
```

สร้าง key ผ่าน API ได้เช่นกัน (`POST /v1/keys` ด้วย key ที่มี `admin:keys`):

```json
{"id": "discord-bot", "scopes": ["whitelist:write", "rcon:execute"], "nodes": ["game-survival"], "rcon_commands": ["list", "say"]}
```

API ตอบเมื่อ VM ทำเสร็จ (ไม่เกิน 60 วินาที):

| สถานะ | ความหมาย |
|---|---|
| 200 | สำเร็จ ได้ `players`, `enabled`, `enforce`, `online_mode` และ `applied` (`live` มีผลทันที, `restart` ต้อง restart 1 ครั้ง, `next-start` server หยุดอยู่) |
| 202 | VM ยังทำไม่เสร็จ ให้อ่านรายการอีกครั้งภายหลัง |
| 403 | key ไม่มี scope, ไม่ได้รับอนุญาตสำหรับ node นี้ หรือคำสั่ง RCON ไม่อยู่ใน `rcon_commands` |
| 422 | ชื่อหรือ UUID ไม่ใช่บัญชี Minecraft Java (ไม่มีอะไรถูกเพิ่ม), ผู้เล่นที่จะลบไม่อยู่ใน whitelist, server หยุดอยู่ หรือ RCON ยังไม่พร้อม (restart 1 ครั้ง) |

ทุกคำขอถูกบันทึกใน audit และรันเป็นงาน Fleet ที่ตรวจสิทธิ์ของ key อีกครั้งก่อนส่งไป VM รายละเอียดอยู่ใน `api/openapi.yaml`
