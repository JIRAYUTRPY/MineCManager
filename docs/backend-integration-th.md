# เชื่อม Website Backend กับ Panel

เอกสารนี้สำหรับเว็บที่มีระบบสมาชิก, inventory และ rank ของตัวเอง โดยให้ **backend ของเว็บเป็นผู้เดียวที่เรียก Panel**

## ภาพรวม

```
Browser ──(1) session ของเว็บ──▶ Website Backend ──(2) API key + private network──▶ Panel ──(3) mTLS──▶ VM agent
```

1. **Browser → Backend:** เว็บมีระบบ login ของตัวเอง browser ไม่เคยเห็น Panel หรือ API key
2. **Backend → Panel:** backend ใช้ API key ที่ได้สิทธิ์น้อยที่สุด จำกัด IP และเข้าถึง Panel ทางเครือข่ายส่วนตัว
3. **Panel → VM:** ระบบเดิมของ Panel

Panel ไม่รู้จักผู้ใช้ของเว็บ backend เป็นผู้ตัดสินว่าผู้ใช้แต่ละคนทำอะไรได้ ส่วน Panel จำกัดว่า backend ทำอะไรได้

## ฝั่งเว็บ: ผูกผู้ใช้กับบัญชี Minecraft

ห้ามรับ UUID ของผู้เล่นจาก frontend ให้พิสูจน์ความเป็นเจ้าของบัญชีก่อน แล้วเก็บคู่ `website_user_id ↔ minecraft_uuid` ไว้ที่ backend:
- **Login with Microsoft (แนะนำ):** Microsoft OAuth → Xbox Live → XSTS → `api.minecraftservices.com` ได้ UUID และชื่อจริง (Azure app ใหม่ต้องยื่นขอสิทธิ์ Minecraft API จาก Mojang ก่อน)
- **โค้ดยืนยันในเกม:** เว็บสร้างโค้ดอายุสั้น แล้วผู้เล่นพิมพ์คำสั่งยืนยันในเกม (ต้องมี plugin รองรับ)

ทุกคำขอให้ใช้ UUID จาก session ฝั่ง server ผู้เล่นทั่วไปจัดการได้เฉพาะของตัวเอง ส่วนแอดมินเว็บจัดการของคนอื่นได้

## ฝั่ง Panel: สร้าง key ให้ backend

ที่ **ผู้ดูแล → API keys** แยก key ตามหน้าที่ (ถ้า key หนึ่งรั่ว ความเสียหายจำกัดอยู่แค่หน้าที่นั้น):

| key | scope | ตั้งเพิ่ม |
|---|---|---|
| `web-inventory` | `players:read`, `inventory:read`, `inventory:write` | node, IP |
| `web-ranks` | `ranks:read`, `ranks:write` | node, IP, **กลุ่ม rank ที่อนุญาต** เช่น `default vip mvp` |
| `web-link` | `whitelist:write` | node, IP |
| `web-console` (ถ้าจำเป็น) | `rcon:execute` | node, IP, **คำสั่งที่อนุญาต** เช่น `list say` |

- **ห้ามให้ `admin:*`:** key ของเว็บต้องไม่มี scope ผู้ดูแล
- **วันหมดอายุ:** ตั้งไว้และหมุน key ตามรอบ (สร้าง key ใหม่ → deploy backend → ยกเลิก key เก่า)
- **เก็บ token:** ใน secret manager หรือตัวแปร env ของ backend เท่านั้น

### IP ที่อนุญาต (`allowed_ips`)

ใส่ IP หรือ CIDR ที่ backend ใช้เรียก Panel ถ้า token รั่วออกไป จะใช้จากที่อื่นไม่ได้ (ตอบ 403) Panel เทียบกับ IP ดังนี้:
- **ต่อตรง:** IP ของผู้เชื่อมต่อ TCP
- **Docker:** ถ้า backend อยู่ใน compose network เดียวกัน จะเป็น IP ของ container ถ้าเรียกผ่าน port ที่ publish ไว้บน host มักเป็น IP gateway ของ Docker ให้ดู IP จริงจาก `key_id` ที่ได้ 403 ใน audit
- **Cloudflare Tunnel:** IP จริงของผู้เรียก (`Cf-Connecting-Ip`)

### เครือข่าย

ไม่ควรเปิด Panel สู่อินเทอร์เน็ต ให้ backend ต่อทาง private network/VPN ถ้าต้องผ่าน Cloudflare Tunnel ให้ครอบ hostname ของ API ด้วย **Cloudflare Access (service token)** แล้วให้ backend ส่ง `CF-Access-Client-Id` และ `CF-Access-Client-Secret` ทุกคำขอ

## เรียก API

ทุกคำขอใส่ `Authorization: Bearer <key>` และควรใส่ `X-MCM-On-Behalf-Of: web:user/<id>` เพื่อให้ audit บันทึกว่าผู้ใช้เว็บคนไหนเป็นคนสั่ง (ใช้ตามรอยเท่านั้น ไม่ได้ใช้ตรวจสิทธิ์) Node ID คือ `<VM>-<server>` เช่น `game-survival`

```bash
H='-H "Authorization: Bearer $KEY" -H "X-MCM-On-Behalf-Of: web:user/42" -H "Content-Type: application/json"'

# Rank (LuckPerms API ผ่าน Paper bridge): key ตั้งได้เฉพาะกลุ่มใน rank_groups และคำตอบคือกลุ่มที่อ่านกลับหลังเปลี่ยน
GET  /v1/nodes/game-survival/ranks        → {"groups": [{"name": "vip", "display_name": "VIP", "weight": 10}, ...]}
POST /v1/nodes/game-survival/ranks        {"player": "Notch", "group": "vip", "action": "set"}   # set | add | remove
GET  /v1/nodes/game-survival/ranks/Notch  → {"primary_group": "vip", "groups": ["vip"], ...}

# Inventory (ผู้เล่นต้องออนไลน์ และต้องมี Paper bridge): อ่านก่อน แล้วเขียนด้วย If-Match
GET  /v1/nodes/game-survival/paper/players/<uuid>/inventory                → slots + sha256
PUT  /v1/nodes/game-survival/paper/players/<uuid>/inventory/3  If-Match:"<sha256 ของ slot 3>"  {"material": "DIAMOND", "amount": 2}

# Whitelist (บัญชีแท้เท่านั้น)
POST /v1/nodes/game-survival/whitelist     {"players": ["Notch"]}
```

รายละเอียด request/response ทั้งหมดอยู่ที่ `api/openapi.yaml`

### สถานะที่ backend ต้องจัดการ

| สถานะ | ความหมาย | ควรทำ |
|---|---|---|
| 200 | สำเร็จ | |
| 202 | VM ยังทำไม่เสร็จใน 60 วินาที | ลองใหม่ภายหลัง หรืออ่านสถานะใหม่ |
| 403 | key ไม่มี scope, ผิด node, ผิด IP หรือกลุ่ม/คำสั่งอยู่นอกที่อนุญาต | อย่าลองซ้ำ ให้ตรวจการตั้งค่า key |
| 404 | ผู้เล่นออฟไลน์ (inventory) | แจ้งว่าต้องออนไลน์อยู่ในเกม |
| 409 | VM agent ไม่ได้ต่ออยู่ | แจ้งว่า server ไม่พร้อม |
| 412 | slot เปลี่ยนระหว่างอ่านกับเขียน | อ่านใหม่แล้วเขียนอีกครั้ง |
| 422 | บัญชี Minecraft ไม่มีจริง, กลุ่มไม่มีใน LuckPerms, ไม่มี LuckPerms, server หยุดอยู่ หรือ RCON ยังไม่พร้อม | แจ้งผู้ใช้หรือแอดมิน |
| 429 | คิวงานของ Panel เต็ม (สูงสุด 100 งาน) | รอแล้วลองใหม่ และทำคิวหรือ rate limit ฝั่ง backend |
| 503 | Panel ต่อ VM, agent หรือ Paper bridge ไม่ได้ (header `X-MCM-Upstream-Status` บอกโค้ดเดิม 502/504) | แสดงข้อความจาก body และอย่าลองซ้ำการเขียนอัตโนมัติ |

## Rank ต้องมีอะไรบน server

- **LuckPerms:** ติดตั้งบน server (ผ่านหน้าปลั๊กอินได้) และสร้างกลุ่มให้ตรงกับที่อนุญาตใน key
- **Paper bridge:** ติดตั้งมากับ VM agent สำหรับ Paper 1.21.x และ 26.x ("ติดตั้ง Agent ใหม่ / อัปเดต" แล้ว restart server 1 ครั้ง)
- **Server รันอยู่:** bridge เปลี่ยนกลุ่มด้วย LuckPerms API ใช้ได้กับผู้เล่นที่ออฟไลน์หรือยังไม่เคยเข้าเกมด้วย
