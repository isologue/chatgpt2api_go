# Login Sentinel runner

Source: https://github.com/Regert888/gpt-auto-register/blob/main/openai_sentinel_quickjs.js
License: GNU Affero General Public License version 3 (see LICENSE).
Upstream attributes an earlier adapter to zc-zhangchen/any-auto-register.

This directory is a separately executed Node program. The Go service exchanges
JSON over stdin/stdout with it. No account password, TOTP secret, OAuth code,
AT or RT is passed to this program. The SDK is fetched at runtime from
sentinel.openai.com and is not distributed here. Local changes: source attribution and successful JSON output now flushes stdout
and exits the one-shot helper, so SDK timers do not retain completed processes.

The source for this bundled runner, its notices and license are included here
and in the Docker image under /usr/local/share/c2go-login-sentinel/.
