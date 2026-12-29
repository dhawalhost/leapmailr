# leapmailr Helm chart

A reusable Helm chart that deploys one or more workloads from a `workloads` map.

## Install

```bash
helm upgrade --install leapmailr ./charts \
  --namespace leapmailr --create-namespace
```

## Private images

If the image on `ghcr.io` is private, give the cluster a GitHub token with the `read:packages` scope:

```bash
kubectl create secret docker-registry ghcr -n leapmailr \
  --docker-server=ghcr.io --docker-username=YOUR_GITHUB_NAME --docker-password=YOUR_TOKEN
helm upgrade --install leapmailr ./charts -n leapmailr \
  --set 'global.imagePullSecrets[0].name=ghcr'
```

## Secrets, database and backups

- `externalSecrets` copies `leapmailr-backend-secrets` and `ghcr` from Vault. Load them with `scripts/vault-load.py` before the first deploy.
- `postgres` runs PostgreSQL with its data in the `leapmailr-db` volume, which stays if the chart is removed.
- A dump is taken every night into the `backups` folder of that volume, and the last 14 are kept. To restore one, stop the backend, then run `pg_restore --clean --if-exists -d leapmailr FILE`. 
- The dumps share a disk with the database. To also copy them to a "LeapMailr server backups" folder in Google Drive for 30 days, sign in once with `scripts/vault-load.py backup`, then set `postgres.backup.offsite.enabled=true`.
- The dumps don't contain `ENCRYPTION_KEY`. Without it, saved provider passwords in a restored database can't be read, so keep a copy of the key outside the server.

## Values model

- `workloads.<name>` defines one component.
- Each workload creates a `Deployment` and (optionally) a `Service` and `Ingress`.

Common keys per workload:
- `enabled`
- `replicas`
- `image.repository`, `image.tag`, `image.pullPolicy`
- `containerPort`
- `service.enabled`, `service.type`, `service.port`
- `ingress.enabled`, `ingress.className`, `ingress.annotations`, `ingress.hosts`, `ingress.tls`
- `env` (map) merged with `global.env`
- `envFrom` appended with `global.envFrom`
- `resources`, `livenessProbe`, `readinessProbe`

This chart deploys the leapmailr backend workload.

## FQDN / Ingress hosts

Set hostnames per workload using `workloads.<name>.ingress.hosts`.

Example:

```yaml
workloads:
  backend:
    ingress:
      enabled: true
      hosts:
        - host: api.leapmailr.example.com
          paths:
            - path: /
              pathType: Prefix
              servicePort: 8080
```

In this repo, deploy-time configuration lives in `charts/values.yaml`.
