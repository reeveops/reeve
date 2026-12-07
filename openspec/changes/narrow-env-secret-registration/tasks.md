# narrow-env-secret-registration - tasks

- [x] 1. `Credential.PublicEnvKeys`; every unlisted value registers (fail closed)
- [x] 2. Providers list region, profile, ID, and path keys as public; githubapp, secret managers, and env passthrough list none
- [x] 3. Registration in preview/apply/refresh/state-login/drift plumbing registers every unlisted value
- [x] 4. Tests: region and path values not masked; tokens and secret-manager values are
