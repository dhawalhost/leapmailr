# LeapMailr

![LeapMailr](static/leapmailr.png)

LeapMailr sits between your app and your email providers. Your code makes one API call. LeapMailr renders the template, sends it through your provider, and switches to a backup provider when the first one is down.

It is open source and self-hosted, and it uses the provider accounts you already have. The dashboard lives in [leapmailr-ui](https://github.com/dhawalhost/leapmailr-ui).

## What it does

- **Failover.** Mark an email service as a backup and LeapMailr uses it when the main one can't accept mail. Each attempt is recorded.
- **A durable queue.** Emails are stored in Postgres before the API answers, so a restart doesn't lose them. Temporary failures are retried up to 5 times over about 5 hours.
- **Honest statuses.** `sent` means a provider accepted the message. If the connection drops at the last moment, the status is `unconfirmed` and nothing is sent twice.
- **Safe retries.** Repeat a call with the same `Idempotency-Key` and only one email goes out.
- **Templates** made from blocks in a visual editor or written as HTML, with `{{variables}}`, lists, previews, test emails and version history.
- **Scheduled and bulk sending**, with per-provider rate limits and one-click unsubscribe headers.
- **Forms.** Receive contact form submissions from a static site, with CAPTCHA, a domain list and spam limits. Each one is saved in an inbox before it is emailed, so a provider outage never loses it. Messages can also go to Slack, Discord or any web address.
- **Alerts** by email and in the dashboard when a provider or form stops delivering.
- **Open and click tracking, suppression lists, contacts and auto-replies.**
- **MFA, API keys limited to sending, and encrypted provider credentials.**

## Run it

You need Docker and OpenSSL.

```bash
git clone https://github.com/dhawalhost/leapmailr.git
cd leapmailr
./scripts/init-env.sh
docker compose up --build
```

The API is now on http://localhost:8080. `curl localhost:8080/health/ready` checks it.

To run without Docker, install Go 1.26 and PostgreSQL 14 or later, fill in the database settings in `.env`, and run `go run .`

## Send an email

1. In the dashboard, add an email service and a template.
2. Create an API key under Settings, API Keys. Choose "Send email only" for servers.
3. Call the API:

```bash
curl https://your-api.example.com/api/v1/email/send \
  -H "Authorization: Bearer sk_live_..." \
  -H "Idempotency-Key: order-1234" \
  -H "Content-Type: application/json" \
  -d '{
    "template_id": "TEMPLATE_ID",
    "to_email": "customer@example.com",
    "template_params": { "name": "Asha" }
  }'
```

The API answers `202` with an `email_id`. `GET /api/v1/emails/{id}` returns the status and every delivery attempt.

| Status | Meaning |
| --- | --- |
| `queued`, `scheduled` | Waiting to be sent |
| `sending`, `retrying` | Being sent, or waiting to try again |
| `sent` | A provider accepted it |
| `delivered`, `opened`, `clicked`, `bounced` | Reported by webhooks or tracking |
| `failed` | Refused, or out of retries. See `error_message` |
| `unconfirmed` | May have been delivered. Not retried, to avoid a duplicate |
| `canceled` | Canceled before sending |

Leave out `template_id` to send your own `subject` with `html`, `text` or both. Use `/email/send-bulk` for up to 1,000 people at a time.

[The documentation](https://leapmailr.dhawalhost.com/docs) lists every public call. It is built from [openapi.yaml](handlers/openapi.yaml), which the server also returns at `/api/v1/openapi.json`. The tests call every example in it.

JavaScript programs can use the [leapmailr package](sdk/javascript):

```js
import { LeapMailr } from 'leapmailr';

const mail = new LeapMailr(process.env.LEAPMAILR_KEY);
await mail.send({ to: 'customer@example.com', template: 'TEMPLATE_ID', data: { name: 'Asha' } });
```

## Sender domains

Customers can only send from domains they have proved are theirs. SendGrid, Amazon SES, Postmark and Resend check this themselves and refuse other senders, so nothing more is needed there.

With any other server, the customer adds a TXT record. It is shown in the dashboard, under Settings, Domains, and looks like this:

```
_leapmailr.example.com  TXT  leapmailr-verify=<token>
```

It covers subdomains too. LeapMailr checks the sender when an email is accepted and again before it goes to a provider, and looks at the record once a day. If the record disappears, the customer gets an alert and has five days to put it back.

Nobody can verify a shared domain like `gmail.com`. An address there works only with a provider that signs in to that company's own server as the same address.

Domains are looked up with the server's DNS settings. Set `DNS_SERVER`, for example `1.1.1.1:53`, to use another one.

## Accounts and limits

If strangers can sign up to your server, set `SENDING_LIMITS=true`. A new account can then send 100 emails in 24 hours. That grows to 500, 2,500 and 10,000 as its emails go out on more days without bouncing. An account is paused when more than 10% of its last week's emails bounce, or when several people report them as spam. Emails that are waiting are kept.

Put your own address in `ADMIN_EMAILS` to get an Accounts page, where you can look at accounts, pause or resume them and give one its own limit. It shows counts, never the content of emails.

## Google

Customers can sign in with Google and save a daily backup of their setup to their own Google Drive. Both stay hidden until you set this up:

1. In the Google Cloud console, create a project, enable the Google Drive API and set up the Google Auth Platform with the user type External.
2. Add the scopes `openid`, `userinfo.email`, `userinfo.profile` and `drive.file`.
3. Create a client of type Web application with the redirect URI `https://your-api.example.com/api/v1/auth/google/callback`.
4. Set `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`, and check that `BASE_URL` and `APP_URL` are right.

### Gmail with a button

Customers can always add Gmail with an app password. To let them connect it with a button instead:

1. Enable the Gmail API in the same Google Cloud project and add the scope `gmail.send` under Data access. It can send and never read.
2. Submit the app for verification. Google treats this scope as sensitive, so it asks for a reason and a short video of the feature. It does not need a security assessment.
3. When it is approved, set `GMAIL_SENDING=true`.

Until then only verified addresses in `ADMIN_EMAILS` see the button. That is enough to try it and to record the video. Google shows them a warning that the app isn't verified.

A backup holds projects, providers, templates, forms, auto-replies and CAPTCHA settings. Provider logins in it are encrypted with `ENCRYPTION_KEY`, so they can only be restored on the same server.

## Contact forms

Create a form in the dashboard and point your HTML at it:

```html
<form action="https://your-api.example.com/api/v1/f/form_KEY" method="post">
  <input type="email" name="email" required>
  <textarea name="message" required></textarea>
  <input type="text" name="_gotcha" style="display:none" tabindex="-1" autocomplete="off">
  <button>Send</button>
</form>
```

The form key is safe to publish. It can only submit to that form, and visitors can't choose who receives the email.

### Files

Turn on "Let people attach files" in a form, and add `enctype="multipart/form-data"` and a file field to your HTML. The dashboard's HTML has both. A message can have 5 files and 10 MB together.

Pictures, PDF, Word, Excel, PowerPoint, text, audio and video are accepted. The content has to match the name. Programs, web pages, archives and documents with macros are refused. The email to you lists the names, and the files stay in the inbox, where only you can download them.

To check files for viruses, run [ClamAV](https://www.clamav.net) and set `CLAMAV_ADDRESS`, for example `clamav:3310`. The Helm chart can run it for you with `clamav.enabled`. A file can be downloaded once it passed, and one with a virus is deleted. Without a scanner, files are marked as not checked.

Files are stored in Postgres, up to 100 MB for each account and `FILES_TOTAL_MB` for the server. The nightly database backup leaves out what is in them.

### Send messages to Slack, Discord or your own server

Add up to five apps to a form in the dashboard, under Forms. Each message is saved in the inbox first and then sent to every app. If an app doesn't answer, LeapMailr tries again for about five hours, shows an alert, and lets you send the message again from the inbox. Slack and Discord use their incoming webhook addresses.

A web address gets a `POST` with this JSON:

```json
{
  "event": "form.message",
  "id": "the message ID",
  "form": {"id": "the form ID", "name": "Contact page"},
  "name": "Asha",
  "email": "asha@example.com",
  "fields": {"name": "Asha", "email": "asha@example.com", "message": "Hello"},
  "received_at": "2026-12-30T12:00:00Z"
}
```

Answer with any 2xx status within 10 seconds. A message can arrive twice if your answer gets lost, so remember the `Idempotency-Key` header, which stays the same.

To check that a request is from LeapMailr, compute HMAC-SHA256 over `X-Webhook-Timestamp`, a dot and the raw body, using the signing secret shown when you added the address. Compare it with `X-Webhook-Signature`, which is `sha256=` and the result in hex. Go programs can use `VerifySignature` from `gokit/webhook`.

### Reply from the inbox

Answer a form message in the dashboard and the visitor gets a normal email from your provider. Their answer goes to the address of the form.

To show answers in the same conversation, the server has to receive email. Any mail server can hand it over by posting the raw email to `/api/v1/inbound`. With a domain on Cloudflare it is free:

1. Pick a subdomain that gets no other mail, such as `in.example.com`. Add it in Cloudflare under Email Routing, Settings, Subdomains, and turn on subaddressing there.
2. Make up a long secret. Set `INBOUND_SECRET` to it and `INBOUND_DOMAIN` to the subdomain on the LeapMailr server.
3. In `deployment/cloudflare-inbound`, set `LEAPMAILR_URL`, run `npx wrangler deploy`, and give the worker the same secret with `npx wrangler secret put INBOUND_SECRET`.
4. In Email Routing, add a rule for `reply@in.example.com` that sends to the worker.

Each conversation has its own signed address, so nobody can write into someone else's. Out-of-office answers are ignored, and files are not kept.

## Delivery events

Each email service has its own webhook URL, returned as `webhook_url`. Paste it into SendGrid or Mailgun to record deliveries, bounces and complaints. Treat it like a password. For other providers, post `{"email", "event", "message_id"}` to the generic URL.

## Going to production

- Set `ENV_MODE=production` and serve the API over HTTPS.
- Set `BASE_URL`, `APP_URL`, `ALLOWED_ORIGINS` and `TRUSTED_PROXIES`. See [.env.example](.env.example).
- Set `SYSTEM_SMTP_URL`, or password reset won't work.
- Set up SPF, DKIM and DMARC for your sending domain with your provider.
- Back up Postgres and `ENCRYPTION_KEY`. Without the key, saved provider credentials can't be read.

You can run several API servers against one database. Each sends from the same queue. Request rate limits are counted per server.

### Changing the encryption key

1. Move the current value to `ENCRYPTION_KEY_PREVIOUS` and set a new `ENCRYPTION_KEY`.
2. Restart. Stored credentials are re-encrypted, and the log says how many.
3. Clear `ENCRYPTION_KEY_PREVIOUS`.

The keys that were once in this repository's `config.env` are public, and the server refuses to start with them.

## Development

```bash
go vet ./...
TEST_DB_PORT=5432 TEST_DB_USER=postgres TEST_DB_PASSWORD=postgres go test ./...
```

The tests in `e2e/` run the real server with a temporary database and a fake mail server. They are skipped if `TEST_DB_PORT` isn't set.

## License

[MIT](LICENSE)
