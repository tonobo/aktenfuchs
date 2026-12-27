# Scan to mail

Nearly every office printer can send a scan by mail. aktenfuchs receives it itself: each address is a way into the archive, with its own owner, tags, sharing and AI rule. No mailbox is needed, and unknown addresses are refused.

## 1. Switch on receiving

With compose, in `.env`:

```sh
AKTENFUCHS_SMTP_LISTEN=:2525
AKTENFUCHS_SMTP_DOMAIN=scan.example.org
SMTP_BIND=0.0.0.0
```

The printer will reach the server on port 2525. Logins need encryption, so mount a certificate and set the paths in a `compose.override.yaml`:

```yaml
services:
  app:
    environment:
      AKTENFUCHS_SMTP_TLS_CERT: /tls/tls.crt
      AKTENFUCHS_SMTP_TLS_KEY: /tls/tls.key
      AKTENFUCHS_SMTP_TLS_LISTEN: :2465
    ports: ["0.0.0.0:2465:2465"]
    volumes: ["./tls:/tls:ro"]
```

The files must be readable for user 10001. Port 2525 then offers STARTTLS, port 2465 speaks TLS at once. The Kubernetes example opens 25 and 587 (STARTTLS) and 465 (TLS). For old printers use an RSA certificate with 2048 bits; many cannot read others.

Tell the app what people have to type into the printer, then run `make up`:

```sh
AKTENFUCHS_SMTP_PUBLIC=starttls://scan.example.org:2525
```

If roles run in separate processes, set `AKTENFUCHS_SMTP_PUBLIC` for the role `web` too. Without any of these settings the app shows printers and mail addresses as not available yet.

**Without a certificate** nobody can log in. There are two ways around that, both only for a network you trust, because everyone in it can read the scans:

- `AKTENFUCHS_SMTP_INSECURE_AUTH=true` allows logins without encryption. The password is readable too. The log warns about it at every start.
- An address without password that only takes mail from allowed senders. A sender is easy to fake, so this keeps out mistakes, not attackers.

In both cases use `none://` in `AKTENFUCHS_SMTP_PUBLIC`.

Do not open these ports to the internet for a printer at home. If other mail servers shall deliver here, a DNS entry of type `MX` has to point to port 25.

## 2. Add an address

In the settings, under **Ways in**, choose the printer. Pick an address with your domain, and optionally the senders you allow. aktenfuchs adds a few characters to the address, so that nobody can guess it, and makes a password. Both are shown when you save; **the password only this once**. It has 16 small letters and digits, without those that look alike. You can choose your own with 12 characters or more, and make a new one at any time.

One address per person or purpose works well:

| You enter | You get, for example | For |
|---|---|---|
| `anna@scan.example.org` | `anna-k7m2xq@scan.example.org` | Anna's letters |
| `private-anna@scan.example.org` | `private-anna-w4hd9c@scan.example.org` | Anna's letters, without AI |
| `shop@scan.example.org` | `shop-3bnt8e@scan.example.org` | the business, tagged as receipt |

The addresses need no DNS entry as long as the printer sends straight to your server. An address stays with its owner: after you delete it, nobody else can get it, because the printer may still send there.

A printer has room for one login only. The login of one address may deliver to all addresses of the same owner. For other people's addresses on the same printer, enter the sender address of the printer as allowed sender and leave the password empty. Then there is no password.

## 3. Set up the printer

The app shows the exact values with the way in. In general:

| Setting | Value |
|---|---|
| SMTP server | name or address of your server, e.g. `scan.example.org` |
| Port and security | 2525 with STARTTLS, or 2465 with SSL/TLS (Kubernetes: 587 or 465) |
| Authentication | on (off if the address has no password) |
| User | the address from step 2 |
| Password | the one from step 2 |
| Sender | an address that you allowed in step 2 |
| Recipient, in the address book | the address from step 2 |

Scan with 300 dpi to PDF. Black and white or grey is enough for letters. Leave the printer's own "high compression" off: it blurs small print.

### Kyocera

These notes are for devices with the web interface *Command Center RX*, such as the ECOSYS M and MA series. They follow Kyocera's guides and were not tried on every model, so names may differ a little.

1. Open the address of the printer in a browser and log in as administrator.
2. **Network Settings → Protocol:** switch on *SMTP (E-mail TX)*. Choose *STARTTLS* or *SSL/TLS* there, not in the mail settings. If TLS is missing here, first enable it under **Security Settings → Network Security**.
3. **Function Settings → E-mail:** enter server and port, switch on *Authentication Protocol* and choose *Other* to type user and password. Enter the *Sender Address*. An *E-mail Size Limit* of 0 means no limit. Use *Test* to check the connection.
4. **Address Book → Machine Address Book:** add a contact with the address from step 2. Then make a *One Touch Key* for it, so that a scan takes two taps.
5. **Date and time** of the printer must be right, or it rejects certificates.

If the connection fails with TLS, look at the certificate settings of the protocol. aktenfuchs wants TLS 1.2 or newer and accepts the older ciphers of that version. Devices that only know TLS 1.0 or 1.1, or not your certificate authority, may need a firmware update. To find out whether TLS is the reason, set `AKTENFUCHS_SMTP_INSECURE_AUTH=true` for a moment, use a throwaway password and send without encryption in your home network; then switch it off and change the password.

## If nothing arrives

- **The printer reports an error:** `docker compose logs app` shows whether it got through. Nothing there means wrong address, port or firewall.
- **Recipient refused (550):** the address in the address book differs from the way in, the way in is switched off, the sender is not allowed, or the device did not log in. The device always gets the same answer, so that nobody can try out addresses; the log of the server names the reason if the address exists.
- **Login refused:** the user is the full address. Set a new password if in doubt. After several wrong attempts even the right password is refused for a while.
- **The printer offers no login:** the connection is not encrypted, see step 1.
- **Sent, but not in the archive:** look into the inbox of the person who owns the way in. aktenfuchs confirms a mail only after it is stored, so a printer that got a confirmation has delivered it.

## Other ways

If the device can only write to a network folder, share a folder with it (for example with Samba) and add it as a watch folder below `AKTENFUCHS_WATCH_ROOT`. The server looks into it every few seconds, so network shares work too. It waits until a file stops growing, then moves it to `done`, or to `failed` with a text file that says why. It needs write access for that. Subfolders and links are ignored, and two watch folders must not lie in one another. Only an administrator of the instance can add such a folder, and only for an owner they manage, such as themselves, a child or a business. Other adults use scan-to-mail.

If the device supports eSCL, also called AirScan or Mopria, you can start scans from the app. To find out, open `http://<printer>/eSCL/ScannerCapabilities` in a browser, and if XML appears, it does. The server only connects to devices in your own network that you allow: set `AKTENFUCHS_CHANNEL_ALLOW=192.0.2.7:443` with the address and port of the scanner, then everybody can add it. With `https`, printers mostly have a certificate of their own; the test in the app names its fingerprint, see `certSha256` in [configuration.md](configuration.md). If a page jams, nothing is stored and all pages have to be scanned again.
