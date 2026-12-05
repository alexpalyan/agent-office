# Agent Office Protocol

This document describes the local contract between the web client, tool hooks, and server.

## HTTP endpoints

| Method and path | Access | Contract |
|---|---|---|
| `GET /` and static assets | Loopback | Serves the embedded web app. |
| `GET /health`, `/config`, `/settings`, `/status` | Loopback | Returns health, public configuration, settings, or aggregate status. |
| `POST /settings` | UI token | Updates supported office settings. |
| `POST /event` | Office token | Accepts a Claude Code event and returns `{ok, agentId?, permissionId?, wait?, prompt?}`. |
| `POST /hook/{codex,antigravity,gemini}` | Office token | Accepts a tool event and returns `{ok, count, permissionId?, wait?}` or `204`. |
| `GET /roster`, `/agents`, `/agents/{id}`, `/sessions`, `/registry` | Loopback | Returns roster, agent/session details, or registry data. Sensitive text is redacted without authorization. |
| `GET /signals`, `/tasks`, `/recap` | Loopback | Returns signals, task boards, or recap data. Sensitive content is redacted as applicable. |
| `GET /permissions`, `/permission/{id}` | Loopback / office token for waiting | Lists requests or waits for a decision. |
| `POST /permission/{id}` | UI token | Sends `allow`, `allow-remember`, or `deny`; returns `{ok, permissionId, status}`. |
| `GET /chat` | Loopback | Returns messages, optionally filtered by `since` and `recipient`. |
| `POST /chat` | Loopback | Submits a page message or supported slash command. |
| `POST /chat/reply`, `/chat/seen`, `/chat/react`, `/chat/video-mode`, `/chat/inbox/read` | Office token | Accepts agent replies, read/reaction state, video mode, or inbox reads. |
| `POST /status` | Office token | Accepts status-line metrics; returns `{ok:true}`. |

Office-token requests use `Authorization: Bearer <token>` or `X-Office-Timestamp` and `X-Office-Signature` (HMAC-SHA256 over `METHOD\nPATH\nTS\nBODY`). The token is stored at `~/.agent-office/auth-token`. The page's UI token is issued only to a trusted WebSocket connection. Open endpoints are restricted to loopback hosts and origins.

## WebSocket `/ws`

Clients negotiate the `agent-office` subprotocol. A trusted client adds `agent-office.token.<token>`. The server first sends `auth` with a `trusted` boolean, then `snapshot` with agents, sessions, statuses, health, MCP servers, pending permissions, signals, task boards, language, and timestamp. Only trusted snapshots contain `uiToken`.

Clients may send `{type:"interact",item:"<furniture-id>"}`. The server broadcasts `office_interaction`. Other broadcasts cover session lifecycle and status, agents, MCP activity, permissions, chat, signals, task boards, health, settings, and office interactions. Read-only clients receive redacted prompt, response, and command text.

## Hooks

Hooks read a JSON event from standard input and send signed requests to the local server. They exit successfully if the server is unavailable so tool operation is not blocked. Claude Code and Codex may return a `decision:block` response with a reason when delivering a prompt. Antigravity returns a decision for `PreToolUse`; Gemini returns the response shape required by its hook protocol. Permission responses include a proof HMAC that the hook verifies before returning a decision.
