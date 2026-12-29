# Kubernetes manifests (optional)

**Deploying with Argo CD?** You don't need these files. The chart in `charts/` copies its secrets from Vault and runs its own database:

1. Load the secrets once: `python3 scripts/vault-load.py`
2. Add `argocd/application.yaml` to Argo CD.

The manifests below are for a cluster without Vault. Set `externalSecrets.enabled=false`, `postgres.enabled=false` and your own `DB_HOST` in the chart's values.

These manifests are optional helpers if you are managing configuration alongside this repo.

## Backend

- `leapmailr-backend-configmap.yaml`: non-secret configuration
- `leapmailr-backend-secret.example.yaml`: **example only** (do not apply as-is)
- `leapmailr-backend-sealedsecret.example.yaml`: **example only** (commit the real sealed secret, not a plaintext secret)

### Create the real Secret

Copy the example and fill in real values:

- Copy `leapmailr-backend-secret.example.yaml` → `leapmailr-backend-secret.yaml`
- Apply it:

```bash
kubectl apply -n leapmailr -f k8s/leapmailr-backend-secret.yaml
kubectl apply -n leapmailr -f k8s/leapmailr-backend-configmap.yaml
```

Recommended for GitOps: use Sealed Secrets / External Secrets instead of committing a plaintext Secret.

## Using Sealed Secrets (recommended)

This workflow lets you commit an encrypted `SealedSecret` to git, and have it materialize into a normal `Secret` at runtime.

### 1. Install the Sealed Secrets controller

Install it once per cluster (namespace commonly `sealed-secrets`). The exact install method depends on your platform; the most common is the Bitnami chart.

### 2. Install `kubeseal` (client)

You run `kubeseal` locally/CI to encrypt the Secret for your cluster.

### 3. Generate and commit a SealedSecret for the backend

Create a plaintext Secret manifest locally (do **not** commit it):

```bash
kubectl create secret generic leapmailr-backend-secrets \
	-n leapmailr \
	--from-literal=DB_PASSWORD='REPLACE_ME' \
	--from-literal=JWT_SECRET="$(openssl rand -base64 48)" \
	--from-literal=ENCRYPTION_KEY="$(openssl rand -base64 32)" \
	--from-literal=SYSTEM_SMTP_URL='smtp://user:password@smtp.example.com:587' \
	--from-literal=NR_LICENSE_KEY='' \
	--dry-run=client -o yaml > /tmp/leapmailr-backend-secret.yaml
```

The server won't start if `JWT_SECRET` is shorter than 32 characters or `ENCRYPTION_KEY` isn't 32 bytes in base64. Keep a copy of `ENCRYPTION_KEY` somewhere safe: saved provider credentials can't be read without it.

If a running server already has a working `ENCRYPTION_KEY`, keep it. To replace it, also add the old value as `ENCRYPTION_KEY_PREVIOUS`, restart once, then remove it.

Seal it for your cluster and write the file you *will* commit:

```bash
# Option A: Use the provided script (recommended)
./scripts/seal-secret.sh \
	/tmp/leapmailr-backend-secret.yaml \
	k8s/leapmailr-backend-sealedsecret.yaml

# Option B: Use kubeseal directly
kubeseal \
	--format yaml \
	< /tmp/leapmailr-backend-secret.yaml \
	> k8s/leapmailr-backend-sealedsecret.yaml
```

Apply (or let GitOps apply) the SealedSecret + ConfigMap:

```bash
kubectl apply -n sealed-secrets -f <sealed-secrets-controller-install.yaml>
kubectl apply -n leapmailr -f k8s/leapmailr-backend-sealedsecret.yaml
kubectl apply -n leapmailr -f k8s/leapmailr-backend-configmap.yaml
```

Notes:
- The created `Secret` name must match what the Helm chart references (`leapmailr-backend-secrets`).
- `leapmailr-backend-sealedsecret.yaml` was sealed in December 2025 with a `JWT_SECRET` and `ENCRYPTION_KEY` that this version refuses. Replace it before deploying.
- Sealed secrets are cluster-specific: re-seal after migrating clusters.
