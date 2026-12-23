# Entity relationships

Columns and constraints are defined in [schema design](schema-design.md).

```mermaid
erDiagram
  users ||--o{ sessions : has
  users ||--o{ project_members : joins
  projects ||--o{ project_members : has
  projects ||--o{ project_servers : "may use"
  servers ||--o{ project_servers : "granted to"
  servers ||--o{ server_enrollment_tokens : has
  servers ||--o{ agent_certificates : has
  servers ||--o{ server_metrics : reports
  projects ||--o{ git_credentials : owns
  projects ||--o{ applications : contains
  servers ||--o{ applications : hosts
  git_credentials |o--o{ applications : authenticates
  applications ||--o{ application_env_vars : has
  applications ||--o{ volumes : has
  applications ||--o{ domains : has
  applications ||--o{ deployments : has
  applications |o--o| deployments : "active deployment"
  applications ||--o{ application_metrics : reports
  deployments ||--o{ deployment_logs : writes
  deployments ||--o| jobs : "carried out by"
  servers ||--o{ jobs : executes
```

## Invariants

| Rule | Enforced by |
|---|---|
| One unfinished job per application | Partial unique index |
| Active deployment belongs to the application | Composite foreign key |
| Git credential belongs to the same project | Composite foreign key |
| Application's server is granted to its project | Composite foreign key for existence, service check for `revoked_at` |
| Hostname is unique in the installation | Unique constraint |
| A deployment has one job | Unique constraint, and creation in one transaction |
| At least one enabled administrator and one owner per project | Service check with row lock |
| Active deployment has status `succeeded` | Same transaction sets both |

## Reading status

`applications.observed_status` is the last report. The API returns `unknown` if the server is not online. Storing `unknown` would erase useful information and need a mass update on every disconnect.
