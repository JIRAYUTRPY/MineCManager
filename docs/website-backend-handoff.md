# Prompt: สร้าง Website (frontend + backend) ที่เรียก MineCManager Panel

> คัดลอกไฟล์นี้ทั้งหมดไปวางใน session ใหม่ของ repo เว็บ ส่วนที่ 1 คือโจทย์ ส่วนที่ 2–4 คือสัญญา API ของ Panel ที่ต้องใช้ (Rank API ตามเวอร์ชันที่ใช้ Paper bridge + LuckPerms API ส่วนอื่นตั้งแต่ PR #19)

---

## ส่วนที่ 1: โจทย์

สร้างเว็บสำหรับ Minecraft server ใน repo นี้ ประกอบด้วย **frontend** และ **backend** โดย backend เป็นผู้เดียวที่เรียก **MineCManager Panel** (ระบบจัดการ server ที่มีอยู่แล้ว) ส่วน browser ห้ามเรียก Panel ตรงและห้ามเห็น API key ของ Panel

### ฟีเจอร์
1. **Authentication ของเว็บ:** สมัคร/ล็อกอิน และ session (cookie แบบ HttpOnly + Secure + SameSite) แยกบทบาท `player` และ `admin`
2. **ผูกบัญชี Minecraft (Java):** ผู้ใช้พิสูจน์ว่าเป็นเจ้าของบัญชีจริง แล้ว backend เก็บ `user_id ↔ minecraft_uuid`
   - วิธีหลัก: Login with Microsoft (OAuth 2.0 + PKCE) → Xbox Live → XSTS → `https://api.minecraftservices.com/authentication/login_with_xbox` → `GET /minecraft/profile` ได้ UUID และชื่อจริง
   - **ห้ามรับ UUID หรือชื่อผู้เล่นจาก frontend เพื่อระบุตัวตน** ทุกคำขอใช้ UUID จาก session ฝั่ง backend
   - หลังผูกสำเร็จ (ไม่บังคับ) เพิ่มผู้เล่นเข้า whitelist ผ่าน Panel
3. **Inventory management:** ผู้เล่นดู inventory ของตัวเอง ส่วนแอดมินดูและแก้ของผู้เล่นคนใดก็ได้ ใช้ได้เฉพาะตอนผู้เล่นออนไลน์
4. **Rank management:** แสดง rank ของผู้เล่น และแอดมิน (หรือระบบร้านค้า) ตั้ง rank ผ่าน Panel ได้เฉพาะกลุ่มที่ key อนุญาต
5. **Audit ฝั่งเว็บ:** บันทึกว่าผู้ใช้เว็บคนไหนสั่งอะไร และส่ง `X-MCM-On-Behalf-Of` ไปให้ Panel บันทึกด้วย

### ข้อกำหนดความปลอดภัย
- **ตรวจสิทธิ์ใน backend:** ตรวจทุกครั้งก่อนเรียก Panel ผู้เล่นทั่วไปจัดการได้เฉพาะ UUID ของตัวเอง
- **เก็บ key ของ Panel:** ใช้ตัวแปร env หรือ secret manager เท่านั้น แยก key ตามหน้าที่ (ส่วนที่ 3) และห้าม log ค่า token
- **ทำ Panel client เป็น module เดียว:** ใส่ `Authorization` และ `X-MCM-On-Behalf-Of` ให้เอง และแปลงสถานะตามส่วนที่ 2.4
- **Rate limit ต่อผู้ใช้:** Panel รับงานในคิวได้สูงสุด 100 งาน
- **เครือข่าย:** backend เรียก Panel ผ่านเครือข่ายส่วนตัว ถ้าต้องผ่าน Cloudflare Tunnel ให้รองรับ header `CF-Access-Client-Id` และ `CF-Access-Client-Secret` (Cloudflare Access service token) ผ่าน env
- **ไม่ส่งคำสั่ง RCON จากข้อความของผู้ใช้:** ใช้ Rank API ซึ่งเปลี่ยนกลุ่มผ่าน LuckPerms API ไม่ใช่คำสั่ง

### Config (env) ที่ backend ต้องมี
```
PANEL_URL=http://panel.internal:9080      # ห้ามเปิดให้ browser เห็น
PANEL_NODE=game-survival                  # node ID ของ server (<VM>-<server>)
PANEL_KEY_INVENTORY=...                   # players:read, inventory:read, inventory:write
PANEL_KEY_RANKS=...                       # ranks:read, ranks:write (+ rank_groups)
PANEL_KEY_WHITELIST=...                   # whitelist:write (ไม่บังคับ)
PANEL_CF_ACCESS_CLIENT_ID= / PANEL_CF_ACCESS_CLIENT_SECRET=   # ไม่บังคับ
RANK_GROUPS=default,vip,mvp               # กลุ่มที่เว็บแสดงให้เลือก (ต้องตรงกับ rank_groups ของ key)
```

---

## ส่วนที่ 2: สัญญา API ของ Panel

### 2.1 ทุกคำขอ
- **Base URL:** `PANEL_URL` และทุก path ขึ้นต้นด้วย `/v1`
- **Header ที่ต้องส่ง:**
  - `Authorization: Bearer <key>`
  - `X-MCM-On-Behalf-Of: web:user/<id>` (ใส่ได้ 1–128 ตัวจาก `A-Z a-z 0-9 _ . : @ / -` ค่าที่ผิดรูปแบบได้ 400) ใช้ตามรอยใน audit ของ Panel เท่านั้น ไม่ได้ใช้ตรวจสิทธิ์
  - `Content-Type: application/json` เมื่อมี body
- **Node ID:** `<VM>-<server>` เช่น `game-survival`
- **คำขอที่รันเป็นงานบน VM (whitelist):** Panel ตอบเมื่องานเสร็จภายใน 60 วินาที ถ้าเกินจะได้ `202 {"job": "...", "status": "running"}` ให้ลองใหม่ภายหลัง
- **Error:** body ของ error เป็นข้อความธรรมดา (text/plain) ไม่ใช่ JSON

### 2.2 Endpoints

**Rank (LuckPerms):** scope `ranks:write` / `ranks:read`
```http
GET /v1/nodes/{node}/ranks                                 # กลุ่มทั้งหมดใน LuckPerms
→ 200 {"groups": [{"name": "mvp", "display_name": "MVP", "weight": 20}, {"name": "vip", ...}, {"name": "default", ...}]}

POST /v1/nodes/{node}/ranks
{"player": "Notch", "group": "vip", "action": "set"}      # action: set | add | remove, group: ^[a-z0-9_-]{1,36}$
→ 200 {"uuid": "069a79f4-44e9-4726-a5be-fca90e38aaf5", "name": "Notch", "primary_group": "vip", "groups": ["vip"], "op": "set", "group": "vip"}

GET /v1/nodes/{node}/ranks/{player}                        # player: ชื่อหรือ UUID
→ 200 {"uuid": "...", "name": "Notch", "primary_group": "vip", "groups": ["vip"]}
```
- `player` เป็นชื่อหรือ UUID ก็ได้ Panel ตรวจกับ Mojang เอง และใช้ได้เฉพาะบัญชี Java ที่มีจริง
- **อ่านและเขียนผ่าน LuckPerms API โดยตรง:** ใช้ได้กับผู้เล่นที่ออฟไลน์หรือยังไม่เคยเข้าเกม และคำตอบของ POST คือกลุ่มของผู้เล่นที่อ่านกลับมาหลังเปลี่ยนแล้ว จึงใช้ยืนยันผลได้เลย
- **`set`** แทนที่กลุ่มและตั้งเป็นกลุ่มหลัก, **`add`** เพิ่มกลุ่ม, **`remove`** เอาออก (`groups` นับเฉพาะกลุ่มแบบถาวรที่ไม่มี context) key ที่จำกัด `rank_groups` (เช่น member, vip, svip) จะ `set` แทนที่ได้เฉพาะกลุ่มเหล่านั้นกับ `default` ผู้เล่นที่เป็น mod/editor/admin จะยังคงกลุ่มนั้นไว้
- **Flow สมาชิก:** อนุมัติ = `POST /whitelist {"players":[name]}` แล้ว `POST /ranks {"player": name, "group": "member", "action": "set"}` · อัปเกรด = `set` เป็น `vip`/`svip` (สืบทอด member) · ยกเลิก = `DELETE /whitelist/{player}` แล้ว `remove` กลุ่ม member/vip/svip ที่มี
- `primary_group` เป็นค่าที่ LuckPerms คำนวณจากน้ำหนักของกลุ่ม (เช่น mod ที่ซื้อ VIP ยังแสดง mod)
- ถ้า `group` ไม่อยู่ใน `rank_groups` ของ key ได้ 403 และถ้าไม่มีกลุ่มนี้ใน LuckPerms ได้ 422
- **สิ่งที่ server ต้องมี:** Paper bridge (ติดตั้งมากับ VM agent สำหรับ Paper 1.21.x และ 26.x) และ LuckPerms และ server ต้องรันอยู่
- ใช้ `GET /v1/nodes/{node}/ranks` แสดงตัวเลือกกลุ่มในเว็บได้ แต่ยังต้องกรองให้เหลือเฉพาะกลุ่มใน `RANK_GROUPS`

**Inventory (Paper bridge):** อ่านได้ทั้งตอนออนไลน์ (สด) และออฟไลน์ (สำเนาล่าสุด อ่านอย่างเดียว) ส่วนการแก้ไขทำได้เฉพาะตอนออนไลน์
```http
GET /v1/nodes/{node}/paper/players                         # scope players:read
→ 200 [{"uuid": "...", "name": "Notch"}]                   # ผู้เล่นที่ออนไลน์

GET /v1/nodes/{node}/paper/players/{uuid}/inventory        # scope inventory:read
→ 200 {"uuid": "...", "name": "Notch",
       "source": "live",                       # ออฟไลน์: "snapshot" และใช้ "captured_at" แทน "observed_at"
       "observed_at": "2026-12-05T10:00:00Z",
       "slots": [{"slot": 0, "material": "DIAMOND_SWORD", "amount": 1, "display_name": "Excalibur",
                  "enchantments": {"sharpness": 5}, "damage": 12, "max_damage": 1561, "lore": ["..."], "sha256": "<hex>"},
                 {"slot": 1, "material": "AIR", "amount": 0, "sha256": "<hex>"}, ...],   # ครบ 41 slot: 0–8 hotbar, 9–35 กระเป๋า, 36–39 เกราะ (รองเท้า→หมวก), 40 มือซ้าย
       "ender_chest": [{"slot": 0, "material": "ENCHANTED_BOOK", "amount": 1, "stored_enchantments": {"mending": 1}}, ...]}   # 27 slot อ่านอย่างเดียว ไม่มี sha256
→ 404 {"error": "...", "code": "no_snapshot"}   # ออฟไลน์และยังไม่มีสำเนา (สำเนาแรกเกิดตอนผู้เล่นออกจากเกมครั้งถัดไป)

PUT /v1/nodes/{node}/paper/players/{uuid}/inventory/{slot}  # scope inventory:write, slot 0–40
If-Match: "<sha256 ของ slot นั้นจากการอ่านล่าสุด>"           # ต้องมีเครื่องหมายคำพูด
{"material": "DIAMOND", "amount": 2, "display_name": "ชื่อ (ไม่บังคับ, ≤128)", "lore": ["≤16 บรรทัด, ≤256 ตัวต่อบรรทัด"]}
→ 200 {"slot": 3, "material": "DIAMOND", "amount": 2, "sha256": "<hex ใหม่>"}
→ 404 {"error": "player must be online", "code": "offline"}   # แก้สำเนาไม่ได้ (กันของซ้ำ)
```
- **สำเนาออฟไลน์:** เก็บตอนผู้เล่นออกจากเกม, ทุก 5 นาทีระหว่างออนไลน์ และตอนปิด server ลบเมื่อไม่ได้อัปเดตเกิน 180 วัน ไม่รวมของใน shulker box หรือ bundle
- `sha256` มีเฉพาะ slot หลักตอน `"source": "live"` ส่วน ender chest และสำเนาไม่มี เพราะแก้ไม่ได้
- `material` เป็นชื่อ Bukkit Material ตัวพิมพ์ใหญ่ (`^[A-Z_]{1,80}$`) และ `amount` ต้องอยู่ระหว่าง 0 ถึงจำนวนซ้อนสูงสุดของไอเทมนั้น
- ล้าง slot ด้วย `{"material": "AIR", "amount": 0}`
- `uuid` ต้องเป็นรูปแบบมีขีด
- **ลำดับที่ต้องทำ:** อ่าน inventory ก่อน แล้วค่อยเขียนด้วย `If-Match` ของ slot นั้น ถ้าได้ 412 แปลว่า slot เปลี่ยนไปแล้ว ให้อ่านใหม่และแสดงข้อมูลล่าสุดให้ผู้ใช้ก่อนเขียนอีกครั้ง

**Whitelist:** scope `whitelist:write` / `whitelist:read`
```http
POST   /v1/nodes/{node}/whitelist            {"players": ["Notch"]}   # 1–100 ชื่อหรือ UUID (บัญชีแท้เท่านั้น)
GET    /v1/nodes/{node}/whitelist
DELETE /v1/nodes/{node}/whitelist/{player}
→ 200 {"players": [{"uuid": "...", "name": "Notch"}], "enabled": true, "enforce": true, "online_mode": true, "applied": "live"}
```
- `applied` มีค่า `live` (มีผลทันที), `restart` (ต้อง restart server 1 ครั้ง) หรือ `next-start` (server หยุดอยู่)

### 2.3 Rank/Whitelist ที่ใช้ node ID
ตั้ง `PANEL_NODE` ไว้ใน config ของ backend ได้เลย ไม่ต้องดึงรายการ node

### 2.4 สถานะและสิ่งที่ backend ควรทำ

| สถานะ | เมื่อไหร่ | ควรทำ |
|---|---|---|
| 200 | สำเร็จ | |
| 202 | งานบน VM เกิน 60 วินาที | แจ้งว่า "กำลังดำเนินการ" แล้วอ่านสถานะใหม่ภายหลัง |
| 400 | body, slot หรือ header ไม่ถูกต้อง | bug ฝั่งเว็บ ให้ log ไว้ |
| 401/403 | key ผิด, หมดอายุ, ถูกยกเลิก, ผิด node, ผิด IP หรือกลุ่ม rank อยู่นอกที่อนุญาต | **อย่าลองซ้ำ** ให้แจ้งแอดมิน |
| 404 | ผู้เล่นไม่ออนไลน์ (inventory) หรือ node ไม่มี | แจ้งผู้ใช้ว่า "ต้องออนไลน์อยู่ในเกม" |
| 409 | VM agent ไม่ได้ต่ออยู่ | แจ้งว่า server ไม่พร้อม |
| 412 | slot เปลี่ยนก่อนเขียน | อ่านใหม่ แสดงค่าล่าสุด แล้วให้ผู้ใช้ยืนยันอีกครั้ง |
| 422 | บัญชี Minecraft ไม่มีจริง, กลุ่มไม่มีใน LuckPerms, ไม่มี LuckPerms, server หยุดอยู่ หรือ RCON ยังไม่พร้อม | แสดงข้อความจาก body |
| 429 | คิวงานของ Panel เต็ม | รอแล้วลองใหม่แบบ backoff |
| 503 | Panel ต่อ VM, agent หรือ Paper bridge ไม่ได้ (header `X-MCM-Upstream-Status: 502` หรือ `504`) หรือ audit ไม่พร้อม | **อย่าลองซ้ำการเขียนอัตโนมัติ** ให้อ่านสถานะก่อน และแสดงข้อความจาก body |
| 502/504 แบบ HTML | มาจาก Cloudflare หรือ proxy เพราะ Panel ไม่ตอบเลย | แจ้งว่า server ไม่พร้อม แล้วลองใหม่ภายหลัง |

---

## ส่วนที่ 3: Key ที่แอดมินต้องสร้างใน Panel

ที่หน้า Panel **ผู้ดูแล → API keys** ให้สร้างแยกตามหน้าที่ และทุกตัวจำกัด node ไว้ที่ server ของเว็บ, ใส่ IP ของ backend และตั้งวันหมดอายุ

| key | scope | ตั้งเพิ่ม |
|---|---|---|
| web-inventory | `players:read`, `inventory:read`, `inventory:write` | |
| web-ranks | `ranks:read`, `ranks:write` | **กลุ่ม rank ที่อนุญาต** เช่น `default vip mvp` (ห้ามรวมกลุ่มแอดมิน) |
| web-whitelist | `whitelist:write` | |

ห้ามให้ scope `admin:*` กับ key ของเว็บ token แสดงครั้งเดียวตอนสร้าง ให้ใส่ลง env ของ backend ทันที

---

## ส่วนที่ 4: OpenAPI (ส่วนที่เว็บใช้)

```yaml
openapi: 3.0.3
info: {title: MineCManager Panel (website subset), version: '1'}
components:
  securitySchemes:
    bearer: {type: http, scheme: bearer}
  parameters:
    Node: {name: node, in: path, required: true, schema: {type: string, example: game-survival}}
    OnBehalfOf:
      name: X-MCM-On-Behalf-Of
      in: header
      required: false
      schema: {type: string, pattern: '^[A-Za-z0-9_.:@/-]{1,128}$', example: 'web:user/42'}
  schemas:
    Rank:
      type: object
      properties:
        uuid: {type: string, format: uuid}
        name: {type: string}
        primary_group: {type: string}
        groups: {type: array, items: {type: string}}
        op: {type: string, enum: [set, add, remove], description: Only on changes}
        group: {type: string, description: Only on changes}
    Slot:
      type: object
      required: [slot, material, amount, sha256]
      properties:
        slot: {type: integer, minimum: 0, maximum: 40}
        material: {type: string, example: DIAMOND}
        amount: {type: integer}
        display_name: {type: string}
        sha256: {type: string}
    Inventory:
      type: object
      properties:
        uuid: {type: string, format: uuid}
        name: {type: string}
        observed_at: {type: string, format: date-time}
        slots: {type: array, items: {$ref: '#/components/schemas/Slot'}}
    Whitelist:
      type: object
      properties:
        players:
          type: array
          items: {type: object, properties: {uuid: {type: string, format: uuid}, name: {type: string}}}
        enabled: {type: boolean}
        enforce: {type: boolean}
        online_mode: {type: boolean}
        applied: {type: string, enum: [live, restart, next-start]}
    Pending:
      type: object
      properties:
        job: {type: string}
        status: {type: string}
        note: {type: string}
security: [{bearer: []}]
paths:
  /v1/nodes/{node}/ranks:
    get:
      summary: Every LuckPerms group (scope ranks:read or ranks:write)
      parameters: [{$ref: '#/components/parameters/Node'}, {$ref: '#/components/parameters/OnBehalfOf'}]
      responses:
        '200':
          description: Groups, highest weight first
          content:
            application/json:
              schema:
                type: object
                properties:
                  groups:
                    type: array
                    items: {type: object, properties: {name: {type: string}, display_name: {type: string}, weight: {type: integer}}}
        '422': {description: LuckPerms not installed}
    post:
      summary: Set, add or remove a LuckPerms group, answered with the groups read back (scope ranks:write; group within the key's rank_groups)
      parameters: [{$ref: '#/components/parameters/Node'}, {$ref: '#/components/parameters/OnBehalfOf'}]
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [player, group, action]
              properties:
                player: {type: string, description: Minecraft Java name or UUID}
                group: {type: string, pattern: '^[a-z0-9_-]{1,36}$'}
                action: {type: string, enum: [set, add, remove]}
      responses:
        '200': {description: The player's groups after the change, content: {application/json: {schema: {$ref: '#/components/schemas/Rank'}}}}
        '403': {description: Scope, node, IP or group not allowed}
        '422': {description: Unknown account, group missing in LuckPerms, or LuckPerms not installed}
        '503': {description: Paper bridge, agent or LuckPerms unavailable; read the ranks before retrying}
  /v1/nodes/{node}/ranks/{player}:
    get:
      summary: A player's LuckPerms groups (scope ranks:read or ranks:write)
      parameters:
      - {$ref: '#/components/parameters/Node'}
      - {$ref: '#/components/parameters/OnBehalfOf'}
      - {name: player, in: path, required: true, schema: {type: string}}
      responses:
        '200': {description: Groups, content: {application/json: {schema: {$ref: '#/components/schemas/Rank'}}}}
        '422': {description: Unknown account or LuckPerms not installed}
  /v1/nodes/{node}/paper/players:
    get:
      summary: Online players (scope players:read)
      parameters: [{$ref: '#/components/parameters/Node'}, {$ref: '#/components/parameters/OnBehalfOf'}]
      responses:
        '200':
          description: Online players
          content:
            application/json:
              schema: {type: array, items: {type: object, properties: {uuid: {type: string, format: uuid}, name: {type: string}}}}
  /v1/nodes/{node}/paper/players/{uuid}/inventory:
    get:
      summary: An online player's 41 slots with per-slot hashes (scope inventory:read)
      parameters:
      - {$ref: '#/components/parameters/Node'}
      - {$ref: '#/components/parameters/OnBehalfOf'}
      - {name: uuid, in: path, required: true, schema: {type: string, format: uuid}}
      responses:
        '200': {description: Inventory, content: {application/json: {schema: {$ref: '#/components/schemas/Inventory'}}}}
        '404': {description: Player offline}
  /v1/nodes/{node}/paper/players/{uuid}/inventory/{slot}:
    put:
      summary: Replace one slot; amount 0 with AIR clears it (scope inventory:write)
      parameters:
      - {$ref: '#/components/parameters/Node'}
      - {$ref: '#/components/parameters/OnBehalfOf'}
      - {name: uuid, in: path, required: true, schema: {type: string, format: uuid}}
      - {name: slot, in: path, required: true, schema: {type: integer, minimum: 0, maximum: 40}}
      - {name: If-Match, in: header, required: true, description: 'The slot''s sha256 from the last read, quoted', schema: {type: string, example: '"3f64e5..."'}}
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              required: [material, amount]
              properties:
                material: {type: string, pattern: '^[A-Z_]{1,80}$'}
                amount: {type: integer, minimum: 0, maximum: 64}
                display_name: {type: string, maxLength: 128}
                lore: {type: array, maxItems: 16, items: {type: string, maxLength: 256}}
      responses:
        '200': {description: The new slot, content: {application/json: {schema: {$ref: '#/components/schemas/Slot'}}}}
        '404': {description: Player offline}
        '412': {description: Slot changed since the read; read again}
  /v1/nodes/{node}/whitelist:
    get:
      summary: Whitelist (scope whitelist:read or whitelist:write)
      parameters: [{$ref: '#/components/parameters/Node'}, {$ref: '#/components/parameters/OnBehalfOf'}]
      responses:
        '200': {description: Whitelist, content: {application/json: {schema: {$ref: '#/components/schemas/Whitelist'}}}}
    post:
      summary: Add real Minecraft Java accounts (scope whitelist:write)
      parameters: [{$ref: '#/components/parameters/Node'}, {$ref: '#/components/parameters/OnBehalfOf'}]
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [players]
              properties:
                players: {type: array, minItems: 1, maxItems: 100, items: {type: string}}
      responses:
        '200': {description: Updated, content: {application/json: {schema: {$ref: '#/components/schemas/Whitelist'}}}}
        '422': {description: Not a Minecraft Java account (nothing changed)}
  /v1/nodes/{node}/whitelist/{player}:
    delete:
      summary: Remove a player (scope whitelist:write)
      parameters:
      - {$ref: '#/components/parameters/Node'}
      - {$ref: '#/components/parameters/OnBehalfOf'}
      - {name: player, in: path, required: true, schema: {type: string}}
      responses:
        '200': {description: Updated, content: {application/json: {schema: {$ref: '#/components/schemas/Whitelist'}}}}
        '422': {description: Not on the whitelist}
```

### คำขอให้ทำใน session ใหม่
1. เสนอ stack และโครงสร้าง repo (frontend, backend และ Panel client module) แล้วรอให้ฉันยืนยันก่อนเริ่มเขียน
2. เขียน Panel client ตามส่วนที่ 2 และ 4 พร้อม test ที่ mock Panel ทุกสถานะในตาราง 2.4
3. ทำ auth, การผูกบัญชี Microsoft, หน้า inventory และหน้า rank ตามลำดับ
