# narrow-env-secret-registration

## Why

Redaction registration masked EVERY auth env value. That included region
values (`AWS_REGION`), profile names, and credential file paths, which are
operator-meaningful: engine output showed `[redacted]` where useful values
should be readable, hurting `reeve explain` and debugging more than it
protected anything.

## What

`Credential` gains `PublicEnvKeys`: the env variables whose values are NOT
secret. Every other value is registered, so the default stays fail-closed and
a key a provider adds later is masked until someone lists it.

- public lists: awsoidc and the AWS profile/SSO providers (region and
  profile names), gcpwif and gcloud ADC (the credentials-file path), and
  azurefed (tenant, client, and subscription IDs).
- no list (every value registered): githubapp, the secret-manager
  providers, and `env_passthrough`.

The redaction registration in preview, apply, refresh, state login, and drift
mask every value except the listed public keys. Stop-and-report condition checked: every
provider can classify.

## Scope

- `internal/auth` (Credential field + provider classification).
- The run plumbing that registers env values into the redactor
  (`resolveAuthEnv`/`resolveStateAuthEnv` and their callers).

## Impact

- No config change.
- Engine output shows more non-secret text (region and path values); every
  credential value still masks as `[redacted]`.
