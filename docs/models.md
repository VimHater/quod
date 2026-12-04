# Models and providers

Back to the [README](../README.md).


Models are named `PROVIDER:MODEL`. `PROVER_MODEL` searches for proofs;
`AUX_MODEL` splits input, formalizes, back-translates and explains. Set them
in `.env` or override them with `-model` / `-aux-model`.

| Provider | Example | Configure | Notes |
|---|---|---|---|
| `deepseek` | `deepseek-flash`, `deepseek:deepseek-v4-pro` | `DEEPSEEK_API_KEY` | bare `deepseek-*` ids work too |
| `9router` | `9router:cx/gpt-6.2-sol` | `NINEROUTER_BASE_URL`, `NINEROUTER_API_KEY` | OpenAI-compatible gateway; prices unknown, counted as $0 |
| `openai` | `openai:gpt-6.2` | `OPENAI_API_KEY` (`OPENAI_BASE_URL`) | prices unknown, counted as $0 |
| `anthropic` | `anthropic:claude-opus-5-5` | `ANTHROPIC_API_KEY` (`ANTHROPIC_BASE_URL`) | Claude API: streaming, adaptive thinking, native tools |
| `claude-cli` | `claude-cli:opus` | logged-in `claude` CLI | bills your personal subscription: `prove`, or a server only you use with `-allow-claude-cli` |

Defaults: prover `deepseek-flash`; aux `deepseek-flash`, or the prover model
when DeepSeek is not configured. Formalization quality matters as much as
the prover: a weak aux model can produce statements that are false or
unprovable as written.

A comma-separated list rotates between models, e.g. for development
`PROVER_MODEL=deepseek-v4-pro,claude-cli:opus,9router:cx/gpt-6.2-sol`:
parallel proof sessions take the next model in turn and keep it for the
whole session; auxiliary calls rotate per call.

`claude-cli` runs each call as `claude -p` with the same model, effort,
adaptive thinking and 64K output cap as the `anthropic` provider. The CLI
still adds a few things the API client does not send (an Agent SDK identity
line, account and environment context) and tools are described in the
prompt instead of passed natively, so results can differ slightly from the
API.

Effort maps per provider: `none` becomes `low` for Claude (thinking cannot
be turned off) and is left to the model's default on OpenAI-compatible
endpoints; `max` becomes `high` there.
