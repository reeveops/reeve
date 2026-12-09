<!-- reeve:pr-comment:v1 -->
## 🔴 reeve · apply · run #12 · [commit deadbee]

**1 stack failed · 1 stack blocked**

| Stack | Env | ➕ Add | 🔄 Change | ➖ Delete | 🔁 Replace | Duration | Status |
|---|---|---|---|---|---|---|---|
| db/prod | prod | 0 | 0 | 0 | 0 |  | 🔴 failed |
| api/prod | prod | 0 | 0 | 0 | 0 |  | 🔒 blocked |

---

### db/prod · prod · 🔴 failed

  **Error:** resolve state credentials: aws_oidc: AssumeRoleWithWebIdentity: AccessDenied

  **Next:** check the state backend credentials in .reeve/auth.yaml (`reeve lint` validates them), then retry

---

### api/prod · prod · 🔒 blocked

**Blocked:** approvals not satisfied (`approvals`)

  **Next:** get the required approvals (`/reeve explain` lists them), then comment `/reeve apply`

