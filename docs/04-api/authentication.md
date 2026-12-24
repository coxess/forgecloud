# Authentication and authorisation

## Endpoints

Implemented so far: `bootstrap`, `login`, `logout` and `me`. The rest arrive with account management. `api/openapi.yaml` lists what the server serves.

| Method and path | Purpose | Access |
|---|---|---|
| `POST /auth/bootstrap` | Create the first administrator | Public, bootstrap token |
| `POST /auth/register` | Accept an invitation | Public, invitation token |
| `POST /auth/login` | Start a session | Public |
| `POST /auth/password-reset` | Set a password using a reset token | Public, reset token |
| `POST /auth/logout` | End this session | Signed in |
| `GET /auth/me` | Current user and roles | Signed in |
| `POST /auth/password` | Change password, ending other sessions | Signed in |
| `GET /auth/sessions` | List own sessions | Signed in |
| `DELETE /auth/sessions/{id}` | Revoke own session | Signed in |
| `GET /users`, `PATCH /users/{id}` | List, change role or disable | Admin |
| `POST /invitations` | Create an invitation link | Admin |
| `GET /invitations`, `DELETE /invitations/{id}` | List or withdraw | Admin |
| `POST /users/{id}/password-reset` | Create a reset link | Admin |
| `GET /audit-events` | Search audit records | Admin |

Paths are relative to `/api/v1`. The MVP sends no email. The administrator copies invitation and reset links, which removes a mail server from the installation.

### Login

```http
POST /api/v1/auth/login
Content-Type: application/json

{ "email": "dev@example.com", "password": "correct horse battery staple" }
```

```http
HTTP/1.1 200 OK
Set-Cookie: __Host-fc_session=<token>; Path=/; Secure; HttpOnly; SameSite=Lax

{
  "user": {
    "id": "0198f3a0-0b1c-7d2e-8f30-415263748596",
    "email": "dev@example.com",
    "display_name": "Dev",
    "instance_role": "member"
  }
}
```

Unknown users, disabled users and wrong passwords all return the same `invalid_credentials` after the same hashing work.

### Registration

```json
{ "token": "<invitation token>", "display_name": "Dev", "password": "a long passphrase" }
```

The email and role come from the invitation, not the request.

## Passwords and sessions

- Argon2id, with parameters stored in each hash so they can be raised later. Start from the OWASP recommendation current at implementation time and measure it on the minimum host. Concurrent hashing is limited to protect memory.
- Passwords have 12 to 128 characters with no composition rules, and are checked against a bundled list of common passwords.
- Session tokens are 32 random bytes, and only their SHA-256 hash is stored. Sessions end after 7 days without use or 30 days in total.
- A new session is always issued at login. Password change, reset and disabling an account revoke sessions.

## CSRF

`http.CrossOriginProtection` rejects unsafe cross-origin browser requests. The `SameSite` cookie and a required JSON content type add further layers. Safe methods never change state. CORS is not enabled.

## Roles

Instance administrators manage users and servers and have owner rights in every project. Members see only projects they belong to. Project roles are fixed.

| Action | Viewer | Developer | Owner | Admin |
|---|:-:|:-:|:-:|:-:|
| Read project, applications, deployments, metrics | ✓ | ✓ | ✓ | ✓ |
| Read logs | ✓ | ✓ | ✓ | ✓ |
| Read non-secret variable values | | ✓ | ✓ | ✓ |
| Read secret variable values | | | | |
| Create and edit applications, variables, domains, volumes | | ✓ | ✓ | ✓ |
| Deploy, roll back, start, stop, restart, cancel | | ✓ | ✓ | ✓ |
| Delete applications and volumes | | | ✓ | ✓ |
| Manage Git credentials and members, edit project | | | ✓ | ✓ |
| Delete project | | | ✓ | ✓ |
| Create project | ✓ | ✓ | ✓ | ✓ |
| Grant servers to a project | | | | ✓ |
| Manage servers and users, read audit records | | | | ✓ |

Any user may create a project and becomes its owner, but cannot deploy until an administrator grants it a server. That grant is the real permission to run code.

Application logs may contain anything the application prints. Give viewer access accordingly.
