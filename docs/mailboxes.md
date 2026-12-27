# Mailboxes: sign in with Google and Microsoft

People connect a mailbox under Settings > Ways in > New way > Collect from a mailbox. Most providers need nothing from you: the page explains how to make an app password. This guide is for the person who runs aktenfuchs, and only about two providers. A mail server that signs people in by itself needs nothing from you either, see [below](#mail-servers-with-a-sign-in-of-their-own).

| Provider | Without this setup | With it |
| --- | --- | --- |
| Gmail, Google Workspace | works with an app password, if the account may have one | button "Continue to Google" |
| Outlook.com, Hotmail, Microsoft 365 | does not work, Microsoft takes no passwords for IMAP | button "Continue to Microsoft" |

You register aktenfuchs once at the provider and get a client ID and a client secret. What we say here about the providers is from their help pages, read on 26 December 2026. Their pages may look different by now.

The redirect address for both is the address of your instance (`AKTENFUCHS_BASE_URL`) with this path:

    https://akten.example.org/api/v1/mailboxes/callback

It has to be entered exactly like this. It must be https; only `localhost` may use http.

## Google

1. Open <https://console.cloud.google.com/> and create a project, for example "aktenfuchs".
2. Open Google Auth platform > Get started, and fill in the app name and your mail address.
3. Audience: choose **Internal** if everybody uses accounts of your own Google Workspace. Otherwise choose **External**.
4. Data Access > Add or remove scopes: `https://mail.google.com/`. If it is not in the list, enable the Gmail API for the project (APIs & Services > Library) and look again. This scope is the only one that Google accepts for IMAP. It covers the whole mailbox; aktenfuchs only reads mails, marks or moves the ones it has taken, and creates a folder if somebody asks for it.
5. Clients > Create client > **Web application**. Under "Authorized redirect URIs" enter the redirect address from above. Copy the client ID and the client secret.
6. External only: decide on the publishing status, see below.

### Testing or in production

With **External**, the publishing status (Google Auth Platform > Audience) decides how long a sign-in lasts:

- **Testing**: only the accounts that you list as test users can sign in, at most 100. **Each sign-in ends after 7 days**, and people have to sign in again every week.
- **In production**: sign-ins do not end after a week. Without a review by Google people see a warning that Google has not verified the app; they continue with "Advanced". Google says that apps for a small group, fewer than 100 users, need no verification. That page does not mention scopes for the whole mailbox, which Google calls restricted; if Google asks for a verification after all, use "Testing" or app passwords.

For a family, "In production" without verification is what you want. **Internal** has neither the warning nor the limit.

A sign-in also ends if somebody changes the password of the Google account, withdraws the access, or if it was not used for 6 months. aktenfuchs then shows a button to sign in again.

Pages: [publishing status](https://support.google.com/cloud/answer/15549945), [verification](https://support.google.com/cloud/answer/13464323), [life of a sign-in](https://developers.google.com/identity/protocols/oauth2), [scope for IMAP](https://developers.google.com/workspace/gmail/imap/xoauth2-protocol).

## Microsoft

You need an account with an Entra ID directory (tenant). A Microsoft 365 subscription for companies has one; with a personal account you get one by signing up for Azure.

1. Open <https://entra.microsoft.com/> > Entra ID > App registrations > **New registration**.
2. Name: "aktenfuchs". Supported account types: **Any Entra ID Tenant + Personal Microsoft accounts**. Other types lock out outlook.com or your company.
3. Redirect URI: platform **Web**, and the redirect address from above. Register.
4. Copy the **Application (client) ID** from the overview.
5. Certificates & secrets > New client secret. Choose the lifetime, at most 24 months. Copy the **value**, not the ID: it is shown only once.
6. **Put the end of the secret into your calendar.** After that day no mailbox at Microsoft is fetched until you enter a new secret. Nobody has to sign in again then, unless more than 90 days have passed.

Permissions need not be entered there: aktenfuchs asks for `IMAP.AccessAsUser.All` and `offline_access` when somebody signs in, which Microsoft calls [dynamic consent](https://learn.microsoft.com/en-us/entra/identity-platform/permissions-consent-overview).

Two things people run into:

- **Outlook.com**: IMAP is off by default. Settings > Mail > Forwarding and IMAP > "Let devices and apps use IMAP", then save.
- **Work or school accounts**: the company may demand that an administrator agrees to the app first, or may have switched IMAP off.

A sign-in lasts as long as it is used at least once in 90 days, which aktenfuchs does.

Pages: [register an app](https://learn.microsoft.com/en-us/entra/identity-platform/quickstart-register-app), [IMAP with OAuth](https://learn.microsoft.com/en-us/exchange/client-developer/legacy-protocols/how-to-authenticate-an-imap-pop-smtp-application-by-using-oauth), [Outlook.com settings](https://support.microsoft.com/en-us/office/pop-imap-and-smtp-settings-for-outlook-com-d088b986-291d-42b8-9564-9c414e2aa040).

## Enter the values

    AKTENFUCHS_GOOGLE_CLIENT_ID=…
    AKTENFUCHS_GOOGLE_CLIENT_SECRET=…
    AKTENFUCHS_MICROSOFT_CLIENT_ID=…
    AKTENFUCHS_MICROSOFT_CLIENT_SECRET=…

Both values of a provider belong together. Restart aktenfuchs; the buttons are there.

## Mail servers with a sign-in of their own

Some mail servers, Stalwart for example, let people sign in as Google does. There is nothing to set up: aktenfuchs asks the server what it offers and shows "Sign in at the mail server" if it can use that. The password stays possible. If it is the mail server of the people here, set `AKTENFUCHS_MAIL_SERVER=mail.example.org`, and it becomes a tile of its own next to Gmail and Outlook, called `AKTENFUCHS_MAIL_SERVER_NAME`.

The server needs, all at the same address (`https://`, host and port):

- its description at `/.well-known/oauth-authorization-server` ([RFC 8414](https://www.rfc-editor.org/rfc/rfc8414)), with itself as `issuer`,
- a way to learn who aktenfuchs is: `client_id_metadata_document_supported` ([Client ID Metadata Document](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/), which it reads at `/api/v1/mailboxes/client` of this instance, so `BASE_URL` must be `https://` with a name that the server can reach), or a `registration_endpoint` where web pages introduce themselves without a password ([RFC 7591](https://www.rfc-editor.org/rfc/rfc7591)),
- PKCE with `S256`, refresh tokens, and `urn:ietf:params:oauth:scope:mail` among `scopes_supported`,
- JMAP at `/.well-known/jmap` or `/jmap/session`, with `apiUrl` and `downloadUrl` on the same host.

aktenfuchs looks at the server the person names. Otherwise it follows `_jmap._tcp` of the domain (RFC 8620), then tries the mail server it found, the domain itself and `mail.` in front of it, and last the server that takes the mail of the domain (MX) and `mail.` in front of the domain of that server.

One sign-in can open several mailboxes, for example one's own and that of a club. The person chooses which to connect, and an archive for each. Each becomes a way in of its own. **Their mails are only listed, nothing is taken until the person chooses.** The list has the mails of all folders but drafts, sent mails, junk and trash; the settings of the way in can limit it to some of them. They share the sign-in: signing in again for one repairs the others too, and when the last one is deleted, the server forgets the tokens. aktenfuchs does not withdraw the sign-in at the mail server, as with Google; people do that in their account there.

**Stalwart 1.x** takes no registration of web pages, and says that it reads documents even while that is off. Switch it on in the settings of its OIDC provider: `clientMetadataDocuments` to `sameDomain` if aktenfuchs and the mail server share a domain, otherwise `any`.

A server in a private network can be used only if an administrator of the instance connects it, or if it is in `CHANNEL_ALLOW`.

## What is stored

- The tokens of a sign-in are encrypted with `AKTENFUCHS_SECRET_KEY`, like the passwords of mailboxes. The pages never get them.
- For Google and Microsoft, where people sign in and which mail server gets the tokens is fixed in the program and cannot be configured. Tokens of another mail server go only to the address where the person signed in; it follows no redirects and no names of other hosts.
- A mailbox belongs to the person who signed in, also in an archive with several admins: nobody else can change its folder or look into its folders. When that person leaves the archive, the server forgets the login. The same when they are blocked, if the archive has another admin; otherwise the mailbox rests and goes on when they are let in again. Whoever only waits for approval keeps it.
- To end a sign-in, delete the way in. To withdraw it at the provider: <https://myaccount.google.com/connections>, <https://account.live.com/consent/Manage> or <https://myapps.microsoft.com/>.

## How the provider is found

From the mail address, with a table in the program. For other domains aktenfuchs asks the resolver of the server for the MX records and then for `_imaps._tcp` and `_imap._tcp` (RFC 6186). To learn about a sign-in, it asks the mail server itself, see above. No other service is asked.

The mail servers and the steps on the page come from the help pages of the providers: [Gmail](https://support.google.com/accounts/answer/185833), [iCloud](https://support.apple.com/en-us/102654), [GMX](https://hilfe.gmx.net/pop-imap/einschalten.html), [WEB.DE](https://hilfe.web.de/pop-imap/einschalten.html), [T-Online](https://www.telekom.de/hilfe/apps-dienste/e-mail/app-programm-passwort), [Yahoo](https://help.yahoo.com/kb/SLN15241.html), [mailbox.org](https://kb.mailbox.org/en/private/security-and-privacy/e-mail-password/), [Posteo](https://posteo.de/en/blog/how-to-use-app-passwords-with-posteo), [Fastmail](https://www.fastmail.com/help/articles/360058752854).
