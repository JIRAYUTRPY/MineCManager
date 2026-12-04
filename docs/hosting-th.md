# Hosting: Cloudflare, โดเมน และ Cloud storage

หน้า **Fleet → Hosting** (`/fleet/hosting`) ใช้ตั้งค่าเรื่องต่อไปนี้:
- โดเมนของ Panel: ผ่าน Cloudflare Tunnel หรือ A record
- โดเมนของ Minecraft server แต่ละตัว
- ที่เก็บ backup: Cloudflare R2, AWS S3 หรือบริการที่รองรับ S3

ต้องมีสิทธิ์ `admin:fleet` จึงจะใช้หน้านี้ได้

## 1. เชื่อมบัญชี Cloudflare

1. กด **สร้าง token บน Cloudflare** ระบบจะเปิดหน้าสร้าง API token ที่ติ๊กสิทธิ์ไว้ให้แล้ว ถ้ายังไม่ได้ติ๊ก ให้เลือกเองดังนี้

   | ประเภท | สิทธิ์ | ใช้ทำ |
   |---|---|---|
   | Zone | Zone Read | แสดงรายการโดเมน |
   | Zone | DNS Edit | สร้าง record ของ Panel และ Minecraft |
   | Account | Cloudflare Tunnel Edit | เปิด Panel ผ่าน Tunnel |
   | Account | Workers R2 Storage Edit | เก็บ backup บน R2 |
   | Account | Account Settings Read | หาบัญชีของ token |

   ถ้าต้องการจำกัดสิทธิ์ ให้เลือกเฉพาะ zone ที่ใช้ใน Zone Resources
2. กด Create Token แล้วนำ token มาวางในช่อง **API token** จากนั้นกด **เชื่อมบัญชี**
   - ถ้า token เข้าถึงได้หลายบัญชี จะมีช่องให้เลือกบัญชีก่อน
3. Panel จะเก็บ token ไว้ใน vault ที่เข้ารหัส และไม่แสดง token กลับออกมาอีก จากนั้นจะแสดง ✓/✗ ว่า token ใช้งานแต่ละส่วนได้หรือไม่

### เชื่อมด้วย OAuth (ไม่บังคับ)

Cloudflare รองรับ OAuth สำหรับแอปภายนอกแล้ว แต่ต้องลงทะเบียน client ในบัญชีของคุณเองก่อน:

1. ไปที่ Cloudflare dashboard → **Manage Account → OAuth clients** แล้วสร้าง client ดังนี้
   - ประเภท: public (Authorization Code + PKCE, ไม่มี secret)
   - redirect URI: `https://<โดเมน-panel>/fleet/hosting`
   - scope: เลือกให้ตรงกับตารางด้านบน
2. ตั้งค่าใน `.env` ข้าง `compose.yaml`:
   - `MCM_CF_OAUTH_CLIENT_ID=<client id>`
   - `MCM_CF_OAUTH_SCOPES=<scope ที่เลือก คั่นด้วยช่องว่าง>` ถ้าไม่ใส่ จะใช้ scope ที่ client ลงทะเบียนไว้
   - `MCM_CF_OAUTH_REDIRECT` ใส่เมื่อ URL ที่ใช้เปิด Panel ไม่ตรงกับ redirect URI ที่ลงทะเบียนไว้
3. รัน `docker compose up -d` หน้า Hosting จะมีปุ่ม **เข้าสู่ระบบด้วย Cloudflare (OAuth)**

ข้อจำกัดของ OAuth:
- **redirect:** ต้องเป็น URL ที่ Cloudflare ยอมรับ ซึ่งยังไม่มีเอกสารยืนยันว่า `http://127.0.0.1` ใช้ได้ ส่วนใหญ่จึงต้องเปิด Panel ผ่านโดเมนก่อน โดยใช้ token
- **R2:** ใช้ token แบบ OAuth สร้าง S3 key ไม่ได้ จึงต้องใส่ R2 access key เอง

## 2. โดเมนของ Panel

### Cloudflare Tunnel (แนะนำ)

ใช้ได้แม้ Panel อยู่บนเครื่องที่บ้านหรือบน Mac โดยไม่ต้องมี IP สาธารณะและไม่ต้องเปิด port

1. รัน Panel ด้วย `compose.yaml` ซึ่งมี service `cloudflared` อยู่แล้ว (`docker compose up -d`)
2. เลือก **Cloudflare Tunnel** พิมพ์ subdomain (เช่น `panel`) เลือก zone แล้วกด **เปิดใช้โดเมน**
3. Panel จะทำสิ่งต่อไปนี้ให้:
   - สร้าง tunnel
   - ตั้ง CNAME แบบ proxied
   - ส่ง token ให้ `cloudflared` ผ่าน volume `tunnel`

   ภายในประมาณ 1 นาที สถานะจะเปลี่ยนเป็น **ออนไลน์**
4. ถ้าสถานะค้างที่ "รอ cloudflared" ให้ตรวจด้วย `docker compose ps` และ `docker compose logs cloudflared`

เมื่อเปิดแล้ว ใครก็เข้าหน้า login ได้ จึงควร:
- ใช้รหัสผ่านที่แข็งแรง
- เปิด **Cloudflare Access** (Zero Trust → Access → Applications) ครอบโดเมนนี้ เพื่อบังคับให้ยืนยันตัวตนก่อนถึง Panel
- เปิดดู audit ได้เสมอ เพราะ Panel บันทึก IP จริงของผู้เข้าใช้จาก `Cf-Connecting-Ip` ไว้ใน audit โดยเชื่อค่านี้เฉพาะ request ที่มาจาก tunnel

### A record

ใช้เมื่อ Panel อยู่บนเครื่องที่มี IP สาธารณะ และมี reverse proxy หรือ TLS อยู่แล้ว ให้กรอก IP แล้วเลือกได้ว่าจะผ่าน Cloudflare proxy หรือไม่

## 3. โดเมนของ Minecraft server

- **ผูกตอนติดตั้ง:** ในหน้า **ติดตั้ง Minecraft** ใส่ subdomain และเลือก zone ได้ เมื่อติดตั้งเสร็จ ระบบจะผูกโดเมนให้อัตโนมัติ
- **ผูกภายหลัง:** ในหน้า Hosting ตาราง **โดเมนของ Minecraft server** แสดงทุก server ที่ agent รายงาน กด **ผูกโดเมน**, **แก้** หรือ **ลบ** ได้

สิ่งที่ระบบสร้างให้:
- A record (หรือ AAAA) แบบ **DNS only** ชี้ไปที่ public IP ของ VM เพราะ Cloudflare proxy ไม่รองรับ TCP ของ Minecraft
- SRV record `_minecraft._tcp.<โดเมน>` เมื่อพอร์ตไม่ใช่ 25565 ผู้เล่นจึงพิมพ์แค่ `mc.example.com` ได้

ระบบจะอัปเดตให้เองในกรณีต่อไปนี้:
- **IP ของ VM เปลี่ยน:** เมื่อแก้ public IP ในหน้าเครื่อง VM ระบบจะอัปเดต record ทุกตัวของ VM นั้น
- **ลบ VM:** ระบบจะลบ record ของ VM นั้นด้วย

ยังต้องเปิด TCP game port ใน firewall ของ VM และของผู้ให้บริการ cloud เอง

## 4. Cloud storage สำหรับ backup

| ผู้ให้บริการ | ที่ต้องกรอก |
|---|---|
| Cloudflare R2 | เลือก bucket จากรายการ หรือกด **สร้าง bucket ใหม่** ถ้าติ๊ก "ใช้ key จาก Cloudflare token" ไว้ ไม่ต้องสร้าง R2 key แยก |
| AWS S3 | Bucket, Region (เช่น `ap-southeast-1`), Access key ID และ Secret access key |
| S3-compatible (MinIO, Backblaze B2, Wasabi…) | Endpoint (เช่น `https://s3.us-west-004.backblazeb2.com`), Bucket, Region (ถ้ามี) และ key |

กด **บันทึก** แล้วกด **ทดสอบเขียน/อ่าน/ลบ** เพื่อยืนยันว่า key มีสิทธิ์ครบ จากนั้นในหน้า **สำรองและกู้คืน VM** ให้ติ๊ก **อัปโหลดไป Cloud storage**

เรื่องความปลอดภัยและการเก็บรักษา:
- **key:** VM ไม่เคยได้รับ key เพราะ Panel ส่งให้แค่ presigned URL ที่หมดอายุใน 1 ชั่วโมง
- **การลบ backup เก่า:** ให้ตั้ง lifecycle ของ bucket ที่ผู้ให้บริการ เพราะจำนวนชุดที่ตั้งใน Panel ใช้กับ backup บน VM เท่านั้น
