# راهنمای نصب و انتقال Relay

Relay یک برنامه‌ی تکی است و همه‌ی اطلاعاتش را در یک فایل نگه می‌دارد: `/var/lib/relay/data.json`.

## نصب

روی سرور با کاربر root:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh)
```

یا فایل برنامه‌ی `relay` را خودتان روی سرور بگذارید و اجرا کنید:

```bash
chmod +x relay && ./relay install
```

نصب‌کننده این‌ها را می‌پرسد: پورت پنل، مسیر مخفی وب، IP سرور، (اختیاری) فایل‌های گواهی HTTPS، آدرس 3X-UI همراه با مسیر وب و توکن API (یا نام کاربری و رمز)، آدرس سابسکریپشن، و حساب ادمین. اتصال به 3X-UI را امتحان می‌کند و در آخر آدرس پنل را نشان می‌دهد، مثلا `http://203.0.113.5:2096/k3j9X2p/`.

## انتقال اطلاعات از سرور قبلی (نسخه‌ی قدیمی پایتونی)

۱. روی سرور قدیمی بکاپ بگیرید:

```bash
sudo bash /opt/3xui-reseller/backup.sh
```

فایل در `/var/backups/3xui-reseller/relay-....tar.gz` ساخته می‌شود.

۲. این فایل و برنامه‌ی `relay` را به سرور جدید منتقل کنید (مثلا با scp).

۳. روی سرور جدید:

واردکردن اطلاعات نسخه‌ی قدیمی فقط در نسخه‌ی 2.0.0 وجود دارد. یک بار با آن نصب کنید و بعد به‌روزرسانی کنید:

```bash
RELAY_VERSION=v2.0.0 bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh) --restore /root/relay-....tar.gz
```

```bash
relay update
```

نماینده‌ها، پلن‌ها، مشتری‌ها، درخواست‌ها، اتصال‌های تلگرام و رمزهای عبور منتقل می‌شوند. آدرس 3X-UI را نصب‌کننده دوباره می‌پرسد.

۴. بعد از اینکه مطمئن شدید همه‌چیز درست است، نسخه‌ی قدیمی را از سرور قدیمی کامل پاک کنید:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh) uninstall-old
```

اگر Relay ببیند بیشتر مشتری‌ها در 3X-UI نیستند (معمولا یعنی به 3X-UI اشتباهی وصل است)، آن‌ها را پاک نمی‌کند و از شما می‌پرسد.

## انتقال نسخه‌ی جدید به سرور دیگر

```bash
relay backup                          # روی سرور فعلی
./relay install --restore relay-backup-....json   # روی سرور جدید
```

فایل بکاپ روزانه‌ای که ربات تلگرام برای ادمین می‌فرستد (`.json.gz`) هم همین‌طور کار می‌کند.

## دستورهای روزمره

```bash
relay status          # وضعیت و آدرس پنل
relay update          # به‌روزرسانی به آخرین نسخه
relay backup          # بکاپ در /root
relay reset-password  # رمز فراموش‌شده
relay uninstall       # حذف کامل Relay از سرور (اول پیشنهاد بکاپ می‌دهد)
```

## حذف کامل

`relay uninstall` این‌ها را پاک می‌کند: سرویس، برنامه (`/usr/local/bin/relay`)، پوشه‌ی اطلاعات (`/var/lib/relay`)، کاربر سیستمی `relay` و قانون فایروالی که نصب‌کننده اضافه کرده بود. به 3X-UI دست نمی‌زند.
