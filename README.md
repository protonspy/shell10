# shell10

Lança um coding assistant (**Claude Code** ou **OpenCode**) já configurado para um provider de modelos (**NanoGPT** ou **OpenRouter**), com **DeepSeek** como modelo padrão.

```sh
shell10 nanogpt login          # OAuth no navegador; a chave vai para o secret manager do SO
shell10 claude nanogpt         # Claude Code -> NanoGPT
shell10 opencode openrouter    # OpenCode   -> OpenRouter
shell10                        # relança o que o .shell10.json desta pasta guardou
```

As variáveis são definidas só para o processo do agente. O shell10 não altera o ambiente do usuário, nem `~/.claude/settings.json`, nem `opencode.json`.

## Instalação

```sh
go install github.com/protonspy/shell10@latest
```

Você precisa ter o agente instalado: `claude` ([instalação](https://claude.ai/install.ps1)) e/ou `opencode` (`npm i -g opencode-ai`).

## Login / logout (OAuth)

```sh
shell10 nanogpt login                  # abre o navegador (OAuth PKCE, callback em 127.0.0.1)
shell10 openrouter login
shell10 nanogpt login --no-browser     # NanoGPT: device code (URL + código, aprova em qualquer navegador)
shell10 openrouter login --no-browser  # OpenRouter: cola o código exibido na página
shell10 nanogpt status                 # qual chave seria usada e de onde
shell10 openrouter logout              # apaga a chave guardada
```

- O OAuth dos dois providers devolve uma **API key de longa duração**. Não existe refresh token.
- A chave fica no secret manager do sistema: Windows Credential Manager, macOS Keychain ou Linux Secret Service. Serviço `shell10`, conta `nanogpt` / `openrouter`.
- O `logout` apaga a chave **localmente**. Nenhum dos dois providers tem endpoint de revogação, então revogue a chave no site: [NanoGPT](https://nano-gpt.com/api) · [OpenRouter](https://openrouter.ai/settings/keys).

### Ordem de busca da chave

1. `--env-file <arquivo>`
2. variável de ambiente (`NANOGPT_API_KEY` / `NANO_GPT_API_KEY`, `OPENROUTER_API_KEY`)
3. secret manager (`shell10 <provider> login`)
4. `./.env`
5. `.env` global (`shell10 init` cria: `%APPDATA%\shell10\.env`, `~/.config/shell10/.env`)

## Configuração do projeto (`.shell10.json`)

Todo lançamento lê o `.shell10.json` da pasta atual (e cria o arquivo se ele não existir). Depois grava ali o agente, o provider e os modelos usados. Na próxima vez, `shell10` sozinho repete a mesma configuração.

```sh
shell10 nanogpt opencode --main deepseek/deepseek-v4-pro-0813   # grava
shell10                                                         # reusa
shell10 --small deepseek/deepseek-v4-flash                      # troca o small e grava
shell10 claude                                                  # outro agente, provider do arquivo
shell10 openrouter                                              # outro provider, agente do arquivo
```

```json
{
  "provider": "nanogpt",
  "agent": "opencode",
  "models": {
    "main": "deepseek/deepseek-v4-pro-0813",
    "small": "deepseek/deepseek-v4.1-flash-1214-abliterated"
  }
}
```

- Agente e provider podem vir em qualquer ordem (`shell10 nanogpt opencode` = `shell10 opencode nanogpt`).
- O que vem na linha de comando vence o arquivo; flags de modelo vencem os `models`.
- As chaves de `models` são os nomes das flags: `opus`, `sonnet`, `haiku`, `fable`, `subagent` (Claude Code) e `main`, `small` (OpenCode). Elas só valem para o agente e o provider com que foram gravadas, porque os IDs mudam de um provider para outro.
- `fable` e `subagent` só são gravados quando passados, já que por padrão seguem outro papel.
- `--dry-run` não grava, nem um lançamento que falha antes de iniciar o agente.
- Um arquivo inválido (JSON quebrado, campo ou valor desconhecido, modelo com espaço ou caractere de controle, mais de 64 KiB, symlink) gera erro e não é sobrescrito.
- O arquivo não guarda a chave da API.

## Modelos

Um modelo padrão por provider, usado em todos os papéis (Opus / Sonnet / Haiku / Fable / subagents no Claude Code; main e small no OpenCode):

| provider | modelo padrão |
|---|---|
| NanoGPT | `deepseek/deepseek-v4.1-flash-1214-abliterated` (saída máx. 131k) |
| OpenRouter | `deepseek/deepseek-v4.1-flash-1214` |

Para usar outro modelo num papel, passe as flags abaixo (ex.: `--opus deepseek/deepseek-v4-pro-0813`).

```sh
shell10 nanogpt models              # modelos DeepSeek disponíveis
shell10 openrouter models glm       # filtro livre
shell10 nanogpt models --all --refresh
```

O catálogo público do provider é baixado no `login` e fica em cache por 24h. A cada lançamento:

- **Claude Code**: `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1` carrega os modelos do gateway no `/model`. Desligue com `--no-discovery`.
- **OpenCode**: **todos** os modelos do catálogo (cerca de 600 na NanoGPT e 450 na OpenRouter), com contexto e saída, aparecem no `/models`. A lista vai num arquivo gerado (`<cache>/shell10/opencode-<provider>.json`) apontado por `OPENCODE_CONFIG`, porque passa do limite de 32 KB de uma variável de ambiente no Windows. O provider, a chave e os modelos padrão continuam em `OPENCODE_CONFIG_CONTENT`. Se você usa um `OPENCODE_CONFIG` próprio, ele fica substituído nessa execução, e o shell10 avisa.
- Se um modelo escolhido não existir no catálogo, o shell10 mostra um aviso.

## Flags

```
--env-file <path>   chave a partir deste .env
--dry-run           mostra env e comando sem lançar (chave mascarada)
--ipv6              NanoGPT: endpoint nano-gpt.com para hosts só-IPv6

Claude Code:  --opus --sonnet --haiku --fable --subagent <modelo>
              --1m            acrescenta [1m] aos pins (DeepSeek V4 tem 1M de contexto;
                              sem isso o Claude Code assume 200k)
              --no-pins       não define pins
              --no-discovery  não carrega os modelos do gateway no /model
OpenCode:     --main --small <modelo>   (IDs sem o prefixo do provider)
```

Argumentos desconhecidos vão para o agente. Para passar ao agente uma flag que o shell10 consumiria, coloque-a depois de `--`.

```sh
shell10 claude openrouter --dangerously-skip-permissions
shell10 claude nanogpt --opus deepseek/deepseek-v4-pro-0813:thinking --1m
shell10 opencode nanogpt --main deepseek/deepseek-v4-pro-0813:thinking
```

Aliases: `cc`/`claude-code`, `oc`; `nano`/`nano-gpt`/`ng`, `or`.

## Notas

- **Claude Code**: se você já entrou com uma conta Anthropic, rode `/logout` dentro do Claude Code uma vez e relance. Senão o login antigo tem precedência. Confira com `/status`.
- **OpenCode + NanoGPT**: uma chave salva via `opencode auth login` tem precedência sobre a do shell10.
- O OpenCode recebe a config via `OPENCODE_CONFIG_CONTENT`, que tem precedência sobre a config global e a do projeto.

## Desenvolvimento

```sh
go test ./...
SHELL10_KEYRING_TEST=1 go test -run Keyring ./...   # usa o secret manager real
```
