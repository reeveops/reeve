# Auth - deltas

## MODIFIED Requirements

### Requirement: Retrieved values are mapped explicitly through `env_map` and registered for literal redaction

Every credential env value MUST be registered for literal redaction unless
the provider lists its key in `PublicEnvKeys`. A provider MAY list keys whose
values are not secret, such as regions, profile names, IDs, and credential
file paths, so they stay readable. A key not on that list MUST be registered,
including a key a provider adds later. Credential caches MUST preserve the
list. Drift state login and per-stack drift output MUST use the secret sets
returned by their resolvers.

#### Scenario: Region and path values stay readable

- **GIVEN** a provider that lists `AWS_REGION` or a credentials-file path in
  `PublicEnvKeys`
- **WHEN** the engine prints those values
- **THEN** they are shown unmasked in run output
- **AND** every other value in the credential still renders as `[redacted]`

#### Scenario: A new unlisted key is masked

- **GIVEN** a provider that starts exporting a key not in its
  `PublicEnvKeys`
- **WHEN** its env values are registered for redaction
- **THEN** the new key's value is registered

#### Scenario: A provider with no list registers everything

- **GIVEN** a provider that lists no public keys (secret managers,
  `env_passthrough`, `github_app`)
- **WHEN** its env values are registered for redaction
- **THEN** every value is registered
