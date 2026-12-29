#!/usr/bin/env python3
"""Puts LeapMailr's secrets into Vault and lets the cluster read them.

Run on your own machine:

    python3 scripts/vault-load.py           everything the app needs
    python3 scripts/vault-load.py backup    Cloudflare R2 keys for off-server backups

It asks for a Vault token that may manage policies and sign-in roles. Secrets are
never printed or written to disk. Safe to run again: keys already in Vault are
kept, because a new ENCRYPTION_KEY would make saved provider passwords unreadable.
"""
import base64
import getpass
import json
import os
import secrets
import sys
import urllib.error
import urllib.parse
import urllib.request

ADDR = os.environ.get("VAULT_ADDR", "https://vault.dhawalhost.com").rstrip("/")
GITHUB_USER = os.environ.get("GITHUB_USER", "dhawalhost")
APP = "leapmailr"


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


def backup_keys(token):
    """An R2 token that can only read and write the backup bucket."""
    print("From Cloudflare: R2 > Manage API tokens > Create (Object Read & Write, bucket leapmailr-backups only).")
    endpoint = input("S3 endpoint (https://....r2.cloudflarestorage.com): ").strip().rstrip("/")
    if not (endpoint.startswith("https://") and endpoint.endswith(".r2.cloudflarestorage.com")):
        sys.exit("That is not an R2 endpoint. Leave out the bucket name.")
    key = getpass.getpass("Access Key ID (hidden): ").strip()
    secret = getpass.getpass("Secret Access Key (hidden): ").strip()
    if len(key) != 32 or len(secret) != 64:
        sys.exit("Those don't look right: the key ID has 32 characters and the secret has 64.")
    call(token, "POST", f"secret/data/{APP}/leapmailr-backup",
         {"data": {"ENDPOINT": endpoint, "ACCESS_KEY_ID": key, "SECRET_ACCESS_KEY": secret}})
    print("Done. The backup keys are in Vault.")


def main():
    if sys.argv[1:] not in ([], ["backup"]):
        sys.exit("Usage: vault-load.py [backup]")
    if not ADDR.startswith("https://") and not ADDR.startswith("http://127.0.0.1"):
        sys.exit("VAULT_ADDR must be https.")
    token = os.environ.get("VAULT_TOKEN") or getpass.getpass(f"Vault token for {ADDR} (hidden): ")

    if sys.argv[1:]:
        return backup_keys(token)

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
