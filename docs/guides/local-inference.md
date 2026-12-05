# Local Inference via Modules

Rhizome runs local model inference as companion modules rather than
bundled binaries. Both declare `provides` surfaces (catalog schema v6),
so provider config resolves them through `module://<id>` — no endpoint
URLs to manage.

## LLM: `llama-cpp` / `llama-cpp-vulkan`

[llama.cpp](https://github.com/ggml-org/llama.cpp) `llama-server` serves
an OpenAI-compatible `/v1` API. `llama-cpp` is the CPU build (macOS
binaries carry Metal); `llama-cpp-vulkan` targets discrete-GPU hosts.

```bash
rhizome module install llama-cpp
rhizome module set --secret llama-cpp model_url=https://…/model.gguf
rhizome module set llama-cpp model_sha256=<sha256 of the file>
rhizome module enable llama-cpp
rhizome module start llama-cpp        # ondemand: launches once
```

The weights fetch is digest-pinned and runs before first start; the
`<dest>.digest` sidecar skips re-downloads. Poll `GET
http://127.0.0.1:8080/health` (or `module status llama-cpp`) before use.

To route Rhizome's LLM calls through it, add a `model_list` entry whose
`api_base` is the module URI:

```json
{
  "model_list": [
    {
      "model_name": "local-llama",
      "provider": "openai",
      "model": "local-model",
      "api_base": "module://llama-cpp"
    }
  ]
}
```

`module_autostart: true` on the entry opts into starting a stopped
ondemand module on first use — off by default, since fetching multi-GB
weights because an agent call resolved a provider is an operator
decision. `module://llama-cpp/openai_compatible` disambiguates when a
module serves several provide types.

## Speech-to-text: `whisper-cpp`

[whisper.cpp](https://github.com/ggml-org/whisper.cpp) `whisper-server`
serves `/v1/audio/transcriptions` — the OpenAI audio API shape the ASR
provider expects.

```bash
rhizome module install whisper-cpp
rhizome module set --secret whisper-cpp model_url=https://…/ggml-small.bin
rhizome module set whisper-cpp model_sha256=<sha256>
rhizome module enable whisper-cpp
rhizome module start whisper-cpp
```

Then add a `model_list` entry with `api_base: "module://whisper-cpp"` —
the audio transcription path detects the `module://` scheme and selects
the whisper-server protocol client (`openai_audio` provide type) before
the API-key gates, so no key is needed:

```json
{
  "model_list": [
    {
      "model_name": "local-whisper",
      "provider": "openai",
      "model": "whisper-1",
      "api_base": "module://whisper-cpp"
    }
  ]
}
```

Same resolution contract as llama.cpp: running-or-error,
`module_autostart` opt-in per model entry.

## Notes

- Both modules are `ondemand`: `module start` launches the server once;
  a crash or exit is final until restarted — there is no supervision.
- `model_url`/`model_sha256` are required fields; `module status` lists
  them under `missing` until set. `model_url` is a secret (signed-token
  URLs are sensitive).
- Platform coverage: llama.cpp cpu on linux amd64/arm64, darwin
  amd64/arm64, windows amd64/arm64 (+ vulkan variant); whisper.cpp on
  linux amd64/arm64, windows amd64, macOS arm64.
- For remote OpenAI-compatible endpoints you don't host, use a plain
  `base_url` — `module://` is only for module-served surfaces.
