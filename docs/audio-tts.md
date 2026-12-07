# 语音合成（TTS）

接口：`POST /v1/audio/speech`，使用调用密钥：`Authorization: Bearer YOUR_KEY`。

## 请求

请求体为 JSON：

```http
POST /v1/audio/speech
Authorization: Bearer YOUR_KEY
Content-Type: application/json
```

```json
{
  "model": "gpt-tts",
  "input": "你好，欢迎使用语音合成。",
  "voice": "alloy",
  "response_format": "mp3",
  "speed": 1
}
```

- `input`：必填，待朗读的非空文字。整个 JSON 请求体最多 1 MiB。
- `model`：默认 `gpt-tts`，为兼容调用方及日志使用的标识，不直接作为网页对话模型传给上游。创建朗读消息使用服务器的 `CORE_UPSTREAM_MODEL`（未指定时回退 `auto`）。
- `voice`：默认 `cove`。支持网页音色 `juniper/maple/cove/breeze/orbit/glimmer/ember/fathom/vale`，以及 `alloy/ash/coral/echo/fable/onyx/nova/sage/shimmer`，原样透传给上游。实际可用性由上游决定。
- `response_format`：默认 `mp3`。接受 `mp3/opus/aac/flac/wav/pcm` 并传给上游，不做本地音频转码；上游不支持的格式会返回错误。
- `speed`：省略或传 `1`。网页朗读链路没有已确认的变速参数，其他速度返回 `400 unsupported_parameter`，不会静默忽略。

## 返回

成功返回 HTTP 200，响应体直接为音频二进制，不是 JSON、Base64 或音频 URL。`Content-Type` 使用上游实际的音频类型，例如 `audio/mpeg`。

PowerShell 示例：先将上面的 JSON 保存为 UTF-8 编码的 `speech.json`，然后执行：

```powershell
curl.exe "http://127.0.0.1:9080/v1/audio/speech" -H "Authorization: Bearer YOUR_KEY" -H "Content-Type: application/json" --data-binary "@speech.json" --output speech.mp3
```

请先确认 HTTP 状态码为 200，失败响应是 JSON 错误体，不能作为音频播放。

## 实现与限制

网页的 `/backend-api/synthesize` 只能朗读已有的助手消息。因此先要求对话模型原样输出输入文字，取得会话和消息 ID，再朗读该消息。建消息与朗读复用同一账号、代理、Cookie 和会话指纹。若模型改写原文，则返回 `audio_text_mismatch`，按现有切号配置尝试其他账号，不朗读改写后的内容。首尾空白及 CRLF/LF 差异不视为改写。

- 仅使用 Web 账号，并遵守调用密钥的分组限制。仅允许 Codex 的密钥返回 `403 audio_route_not_allowed`。
- 与聊天、搜索、语音转写共享 `CORE_TEXT_CONCURRENCY`；并发满返回 `429 text_concurrency_full`。
- 账号校验、建消息、等待下载名额、合成下载及切号共享 `CORE_TEXT_TIMEOUT` 总预算；到期返回 `504 audio_timeout`。
- 合成下载共享 `CORE_DOWNLOAD_CONCURRENCY`。响应体按流写入临时文件，最大大小沿用 `CORE_MAX_FILE_BYTES`，下载完整后再返回客户端，避免半截音频触发不了切号。
- 限流、账号失效、下载中断等沿用现有错误分类与 `CORE_SWITCH_RETRIES` 切号上限。上游错误保留原始响应供调用日志排查。
- 日志记录为“语音”，保留原始请求及实际响应，阶段包括账号校验、语音文本准备、语音合成与下载。音频响应按现有报文日志策略落盘、清理，不写成 Base64 塞入数据库。
- 临时音频随请求结束删除；进程异常遗留的临时文件在启动清理中回收。
- 目前为同步接口，不支持 `async` 或流式音频输出。不提供音频翻译；`/v1/audio/translations` 仍返回 501。

## 常见错误

| HTTP 状态码 | 错误码 | 含义 |
| --- | --- | --- |
| 400 | invalid_voice | 不支持的音色 |
| 400 | invalid_audio_format | 不支持的音频格式 |
| 400 | unsupported_parameter | 传入了不支持的变速值 |
| 403 | audio_route_not_allowed | 调用密钥未允许 Web 线路 |
| 429 | text_concurrency_full | 文本与语音共享并发已满 |
| 502 | audio_text_mismatch | 对话模型改写了待朗读文字 |
| 502 | audio_message_missing | 没有可朗读的会话或消息标识 |
| 502 | audio_synthesis_invalid_response | 合成接口返回文本或错误页 |
| 502 | audio_synthesis_read_failed | 音频读取中断或不完整 |
| 502 | audio_output_too_large | 音频超过配置的文件大小上限 |
| 504 | audio_timeout | 语音任务总预算耗尽 |

上游返回的认证、限流和内容审核错误遵循项目现有分类，具体状态码与错误码以实际返回为准。
