#!/usr/bin/env python3
"""Puts LeapMailr's secrets into Vault and lets the cluster read them.

Run on your own machine:

    python3 scripts/vault-load.py           everything the app needs
    python3 scripts/vault-load.py backup    Google Drive sign-in for off-server backups
    python3 scripts/vault-load.py google    Google sign-in and Drive backups for customers

It asks for a Vault token that may manage policies and sign-in roles. Secrets are
never printed or written to disk. Safe to run again: keys already in Vault are
kept, because a new ENCRYPTION_KEY would make saved provider passwords unreadable.
"""
import base64
import datetime
import getpass
import hashlib
import http.server
import json
import os
import secrets
import sys
import urllib.error
import urllib.parse
import urllib.request
import webbrowser

ADDR = os.environ.get("VAULT_ADDR", "https://vault.dhawalhost.com").rstrip("/")
GITHUB_USER = os.environ.get("GITHUB_USER", "dhawalhost")
APP = "leapmailr"
GOOGLE_AUTH = "https://accounts.google.com/o/oauth2/v2/auth"
GOOGLE_TOKEN = "https://oauth2.googleapis.com/token"
# Lets the job see only the files it created, not the rest of the Drive.
DRIVE_SCOPE = "https://www.googleapis.com/auth/drive.file"


def call(token, method, path, body=None, ok=()):
    request = urllib.request.Request(
        f"{ADDR}/v1/{path}",
        data=None if body is None else json.dumps(body).encode(),
        method=method,
        headers={"X-Vault-Token": token, "User-Agent": "leapmailr-setup", "Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            raw = response.read()
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        if error.code in ok:
            return None
        # The path and status only: a request body holds secrets.
        sys.exit(f"Vault refused {method} {path}: HTTP {error.code}")
    except urllib.error.URLError as error:
        sys.exit(f"Cannot reach {ADDR}: {error.reason}")


def stored(token, path):
    found = call(token, "GET", f"secret/data/{path}", ok=(404,))
    return ((found or {}).get("data") or {}).get("data") or {}


def yes(question):
    return input(f"{question} [Y/n] ").strip().lower() not in ("n", "no")


def pull_secret(token):
    """The GitHub login that downloads the private images."""
    for path in (f"{APP}/ghcr", "hci/ghcr"):
        found = stored(token, path)
        if found.get(".dockerconfigjson") and (path.startswith(APP) or yes("Use the GitHub image token that hci uses?")):
            return found
    typed = getpass.getpass("GitHub token with read:packages (hidden): ").strip()
    if not typed:
        sys.exit("The images are private, so a GitHub token is needed.")
    auth = base64.b64encode(f"{GITHUB_USER}:{typed}".encode()).decode()
    return {".dockerconfigjson": json.dumps({"auths": {"ghcr.io": {"auth": auth}}})}


def mail_url(token):
    """The mailbox that sends password reset and verification emails."""
    mail = stored(token, "hci/hci-smtp")
    if mail.get("HCI_SMTP_HOST") and mail.get("HCI_SMTP_PASSWORD") and yes(
            f"Send password reset emails through {mail['HCI_SMTP_HOST']}, the mail login the blog uses?"):
        port = str(mail.get("HCI_SMTP_PORT") or "587")
        quote = lambda value: urllib.parse.quote(value, safe="")
        scheme = "smtps" if port == "465" else "smtp"
        return (f"{scheme}://{quote(mail.get('HCI_SMTP_USERNAME', ''))}:{quote(mail['HCI_SMTP_PASSWORD'])}"
                f"@{mail['HCI_SMTP_HOST']}:{port}")
    return getpass.getpass("smtp://user:password@host:587 for account emails (hidden, empty to skip): ").strip()


def google_sign_in(client_id, client_secret):
    """Opens Google's sign-in page and waits for it to send the browser back here."""
    result = {}
    state = secrets.token_urlsafe(24)
    verifier = secrets.token_urlsafe(64)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()

    class Callback(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            query = dict(urllib.parse.parse_qsl(urllib.parse.urlparse(self.path).query))
            ours = query.get("state") == state
            if ours:
                result.update(query)
            self.send_response(200 if ours else 404)
            self.end_headers()
            self.wfile.write(b"You can close this tab and go back to the terminal." if ours else b"")

        def log_message(self, *args):
            pass  # the address holds the sign-in code

    server = http.server.HTTPServer(("127.0.0.1", 0), Callback)
    redirect = f"http://127.0.0.1:{server.server_port}"
    url = GOOGLE_AUTH + "?" + urllib.parse.urlencode({
        "client_id": client_id, "redirect_uri": redirect, "response_type": "code", "scope": DRIVE_SCOPE,
        "access_type": "offline", "prompt": "consent", "state": state,
        "code_challenge": challenge, "code_challenge_method": "S256"})
    print(f"\nSign in with the Google account whose Drive will hold the backups. If no page opens, visit:\n{url}\n")
    webbrowser.open(url)
    while not result:
        server.handle_request()
    server.server_close()
    if "code" not in result:
        sys.exit(f"Google did not allow it: {result.get('error', 'no code returned')}")

    form = urllib.parse.urlencode({
        "client_id": client_id, "client_secret": client_secret, "code": result["code"], "redirect_uri": redirect,
        "code_verifier": verifier, "grant_type": "authorization_code"}).encode()
    try:
        with urllib.request.urlopen(GOOGLE_TOKEN, data=form, timeout=30) as response:
            answer = json.loads(response.read())
    except urllib.error.HTTPError as error:
        sys.exit(f"Google refused the sign-in: HTTP {error.code}. Check the client ID and secret.")
    if DRIVE_SCOPE not in answer.get("scope", "").split():
        sys.exit("Drive access was not ticked on Google's page. Run this again and allow it.")
    if not answer.get("refresh_token"):
        sys.exit("Google gave no lasting sign-in. Run this again.")
    expiry = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=int(answer["expires_in"]))
    return {"access_token": answer["access_token"], "token_type": "Bearer",
            "refresh_token": answer["refresh_token"], "expiry": expiry.strftime("%Y-%m-%dT%H:%M:%SZ")}


def backup_keys(token):
    """A Google sign-in that lets the nightly job add files to Drive."""
    call(token, "GET", "auth/token/lookup-self")  # stop here if the Vault token is wrong
    client_id = input("Google client ID (ends in .apps.googleusercontent.com): ").strip()
    if not client_id.endswith(".apps.googleusercontent.com"):
        sys.exit("That is not a Google client ID.")
    client_secret = getpass.getpass("Google client secret (hidden): ").strip()
    drive = google_sign_in(client_id, client_secret)
    call(token, "POST", f"secret/data/{APP}/leapmailr-backup",
         {"data": {"CLIENT_ID": client_id, "CLIENT_SECRET": client_secret, "TOKEN": json.dumps(drive)}})
    print("Done. The backup sign-in is in Vault.")


def google_keys(token):
    """The Google client that lets customers sign in and save backups to their Drive."""
    path = f"secret/data/{APP}/leapmailr-backend-secrets"
    app = stored(token, f"{APP}/leapmailr-backend-secrets")
    if not app:
        sys.exit("Run this without 'google' first. It creates the keys the server needs.")
    client_id = input("Google client ID (ends in .apps.googleusercontent.com): ").strip()
    if not client_id.endswith(".apps.googleusercontent.com"):
        sys.exit("That is not a Google client ID.")
    client_secret = getpass.getpass("Google client secret (hidden): ").strip()
    if not client_secret:
        sys.exit("The client secret is needed.")
    app.update(GOOGLE_CLIENT_ID=client_id, GOOGLE_CLIENT_SECRET=client_secret)
    call(token, "POST", path, {"data": app})
    print("Done. The server uses it after its next restart.")


def main():
    if sys.argv[1:] not in ([], ["backup"], ["google"]):
        sys.exit("Usage: vault-load.py [backup|google]")
    if not ADDR.startswith("https://") and not ADDR.startswith("http://127.0.0.1"):
        sys.exit("VAULT_ADDR must be https.")
    token = os.environ.get("VAULT_TOKEN") or getpass.getpass(f"Vault token for {ADDR} (hidden): ")

    if sys.argv[1:]:
        return {"backup": backup_keys, "google": google_keys}[sys.argv[1]](token)

    app = stored(token, f"{APP}/leapmailr-backend-secrets")
    kept = bool(app)
    app.setdefault("DB_PASSWORD", secrets.token_hex(24))
    app.setdefault("JWT_SECRET", secrets.token_urlsafe(48))
    app.setdefault("ENCRYPTION_KEY", base64.b64encode(secrets.token_bytes(32)).decode())
    app.setdefault("METRICS_TOKEN", secrets.token_urlsafe(32))
    if not app.get("SYSTEM_SMTP_URL"):
        app["SYSTEM_SMTP_URL"] = mail_url(token)
    ghcr = pull_secret(token)

    call(token, "PUT", f"sys/policies/acl/{APP}-read",
         {"policy": f'path "secret/data/{APP}/*" {{\n  capabilities = ["read"]\n}}\n'})
    call(token, "POST", f"auth/kubernetes/role/{APP}", {
        "bound_service_account_names": [f"{APP}-vault"],
        "bound_service_account_namespaces": [APP],
        "token_policies": [f"{APP}-read"],
        "audience": "vault",
        "token_ttl": "10m",
    })
    call(token, "POST", f"secret/data/{APP}/leapmailr-backend-secrets", {"data": app})
    call(token, "POST", f"secret/data/{APP}/ghcr", {"data": ghcr})

    print("Kept the existing keys." if kept else "Created new keys.")
    if not app["SYSTEM_SMTP_URL"]:
        print("Password reset and verification emails are off until you run this again with a mail login.")
    print(f"Done. Only {APP}/{APP}-vault in the cluster may read secret/{APP}/*.")


if __name__ == "__main__":
    main()
