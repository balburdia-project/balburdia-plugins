# Balburdia Watch (`balburdia-watch`) v0.1.16

Independent unofficial watch-party plugin for streaming movies, series, and anime from your own self-hosted Jellyfin server directly into a Balburdia voice channel, controlled from an interactive player card pinned to a text channel.

## Features

- Direct integration with your own Jellyfin server (API key stored encrypted on the Balburdia server).
- Interactive catalog browser with in-app preview (poster, title, and synopsis) before starting playback.
- Random playback button to start a random movie or the first episode of a random series or anime.
- Live audio track and subtitle switching (local `libass` burn-in when supported, with automatic Jellyfin fallback).
- Quality tiers from `480p` up to `2160p (4K High)` with automatic H.264 level selection (`4.1` up to 1080p, `5.0` for 1440p, `5.1` for 2160p), automatic per-title resolution filtering via `quality_options` (widescreen-aware, e.g. `3840x1600` counts as 4K), and no upscaling beyond the source resolution.
- Optional dedicated GPU hardware transcoding (`auto`, `nvenc`, `vaapi`, `qsv`) with automatic runtime fallback to CPU (`libx264`).

## Quality & Bitrate Profiles

Because WebRTC streaming uses low-latency H.264 without B-frames and a 1-second keyframe interval, each resolution offers a balanced recommended tier and a high-quality tier:

| Key | Resolution | Target Bitrate | H.264 Level | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `480p` | 480p | 1.5 Mbps | 4.1 | Lightweight fallback for slow connections |
| `720p` | 720p | 3 Mbps | 4.1 | Recommended default |
| `720p_high` | 720p High | 5 Mbps | 4.1 | Sharper 720p |
| `1080p` | 1080p | 5 Mbps | 4.1 | Balanced Full HD |
| `1080p_high` | 1080p High | 8 Mbps | 4.1 | Sharper Full HD |
| `1440p` | 1440p (2K) | 10 Mbps | 5.0 | Balanced 2K |
| `1440p_high` | 1440p (2K High) | 14 Mbps | 5.0 | Sharper 2K |
| `2160p` | 2160p (4K) | 16 Mbps | 5.1 | Balanced 4K (dedicated GPU recommended) |
| `2160p_high` | 2160p (4K High) | 24 Mbps | 5.1 | Maximum 4K clarity (dedicated GPU recommended) |

Note on bandwidth: the Balburdia SFU forwards the video stream to each viewer in the voice room, so total server upload scales with `bitrate x viewers` (for example, 4 viewers at `2160p` / 16 Mbps use roughly 64 Mbps of upload).

## Configuration Fields

| Key | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `text_channel_id` | `channel_select` | required | Text channel where the Watch Party card is pinned. |
| `jellyfin_url` | `text` | required | HTTPS address of your self-hosted Jellyfin server. |
| `jellyfin_api_key` | `text` (secret) | required | API key generated in your Jellyfin dashboard. |
| `jellyfin_username` | `text` | `""` | Optional Jellyfin username to scope visible libraries. |
| `default_quality` | `select` | `720p` | Default resolution and bitrate profile (`480p` to `2160p_high`). |
| `default_fps` | `select` | `24` | Frame rate (`24` cinema or `30`). |
| `video_encoder` | `select` | `cpu` | Video transcode encoder (`cpu`, `auto`, `nvenc`, `vaapi`, `qsv`). |
| `preferred_audio_lang` | `text` | `por` | 3-letter ISO language code for default audio track. |
| `preferred_subtitle_lang` | `text` | `por` | 3-letter ISO language code for subtitles, or `off`. |
| `default_volume` | `number` | `80` | Initial audio gain (`10` to `150`). |
| `idle_timeout_seconds` | `number` | `45` | Auto-disconnect timeout when idle or voice room is empty (`5` to `3600`). |
| `auto_delete_requests` | `boolean` | `true` | Delete typed search messages after handling. |
| `bot_name` | `text` | `Balburdia Watch` | Display name in chat and voice rooms. |
| `bot_avatar_url` | `text` | `""` | Optional custom avatar URL. |

## Dedicated GPU Transcoding Guide

By default, the plugin encodes video on the CPU with `libx264 -preset ultrafast -tune zerolatency`. For 2K and 4K streams, you can offload H.264 encoding to a dedicated GPU by changing **Transcode Encoder (CPU / GPU)** (`video_encoder`) in **Server Settings -> Plugins -> Balburdia Watch -> Configure**:

| Mode | FFmpeg Encoder | Hardware |
| :--- | :--- | :--- |
| `cpu` | `libx264` | Software encoding (default, works everywhere) |
| `auto` | Detects `h264_nvenc` -> `h264_qsv` -> `h264_vaapi` | Picks the first supported GPU encoder, or falls back to CPU |
| `nvenc` | `h264_nvenc` | NVIDIA GPUs (e.g. GTX 1050 Ti, GTX 16xx, RTX series) |
| `vaapi` | `h264_vaapi` | AMD / Intel GPUs on Linux (`/dev/dri/renderD128` by default; override with `BALBURDIA_VAAPI_DEVICE`) |
| `qsv` | `h264_qsv` | Intel Quick Sync Video |

### NVIDIA NVENC Setup (e.g. GTX 1050 Ti)

1. Install the NVIDIA driver and `nvidia-container-toolkit` on the host running the Balburdia server.
2. Expose the GPU to the Balburdia container (for example, adding `gpus: all` or NVIDIA `deploy.resources.reservations.devices` in Docker Compose).
3. Ensure the `ffmpeg` binary inside the container/host includes `h264_nvenc` (`ffmpeg -encoders | grep nvenc`).
4. Set **Transcode Encoder** to `nvenc` (or `auto`) in plugin settings and save.
5. Note: Pascal cards like the GTX 1050 Ti encode/decode H.264 and HEVC (H.265) up to 4K in hardware, but do not hardware-decode AV1.

### Automatic Fallback to CPU

If the selected GPU encoder is missing from `ffmpeg`, or if hardware encoding fails before producing the first video frame (for example, missing device permissions or driver mismatch), the plugin logs a warning and retries immediately using CPU (`libx264`) so playback continues without breaking the stream.

## Development

```bash
go test -v ./...
```
