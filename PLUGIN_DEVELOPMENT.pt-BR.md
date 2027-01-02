[English](PLUGIN_DEVELOPMENT.md) | **Portugues (Brasil)**

# Guia de Desenvolvimento de Plugins do Balburdia

Este guia explica como os plugins do Balburdia funcionam, o que desenvolvedores de terceiros conseguem criar sem alterar o `balburdia-server`, quais sao os limites intencionais de seguranca, o contrato de execucao e a especificacao completa de `interactive_card` (v1).

---

## 1. O que Plugins Podem Criar de Forma Independente (Sem Mexer no `balburdia-server`)

Todo plugin roda como um binario nativo isolado (compilado em Go, Rust, C++ ou qualquer linguagem que gere executavel para `linux_amd64`, `linux_arm64` ou `windows_amd64`).

Sem alterar uma linha do `balburdia-server`, um plugin pode:

- Definir um formulario dinamico em **Configuracoes do Servidor > Plugins** usando `config_schema` no `manifest.json` (`text`, `secret`, `number`, `boolean`, `select`, `channel_select`, `textarea`).
- Receber eventos de chat e responder mensagens em Markdown pela API do Balburdia.
- Conectar em salas de voz e transmitir audio/video via WebRTC usando seu token de bot.
- Renderizar cards interativos dentro do chat usando o formato declarativo JSON `interactive_card` (v1) com botoes, dropdowns animados, selos, imagens, cabecalhos e listas.
- Salvar estado e cache proprios dentro do diretorio isolado `BALBURDIA_DATA_DIR`.

---

## 2. Limites Intencionais e Seguranca

Plugins **nao** executam codigo arbitrario no navegador nem quebram o isolamento do servidor:

- **Sem injecao de HTML, CSS ou JavaScript arbitrario:** evita XSS, protege o token de sessao dos usuarios e garante que todo card herde automaticamente os temas (Escuro, Claro, AMOLED, Custom) e animacoes do Balburdia.
- **Sem acesso direto ao banco SQLite** nem a tokens de outros usuarios. O plugin opera exclusivamente pela identidade do proprio bot (`BALBURDIA_BOT_TOKEN`).
- **Sem telas cheias customizadas, abas na barra lateral ou widgets complexos** (como barra de progresso ao vivo arrastavel ou modal de fila com drag-and-drop). Esse tipo de interface exige um renderizador dedicado no `balburdia-server` (como `music_player` e `watch_player`).
- **Distribuicao no Marketplace oficial:** o servidor le `registry.json` e os pacotes em `https://github.com/balburdia-project/balburdia-plugins/releases/download/`. Para desenvolvimento local ou testes privados, servidores self-hosted podem apontar para uma pasta local usando a variavel de ambiente `BALBURDIA_PLUGINS_LOCAL_DIR`.

---

## 3. Contrato de Execucao

### Variaveis de Ambiente Fornecidas pelo Balburdia

| Variavel | Descricao |
| :--- | :--- |
| `BALBURDIA_API_URL` | URL HTTP base do servidor Balburdia (ex.: `http://127.0.0.1:8080`). |
| `BALBURDIA_SERVER_ID` | ID do servidor onde esta instancia do plugin roda. |
| `BALBURDIA_PLUGIN_ID` | ID unico do plugin definido no `manifest.json`. |
| `BALBURDIA_PLUGIN_TOKEN` | Segredo compartilhado para autenticar chamadas do servidor para o plugin. |
| `BALBURDIA_BOT_TOKEN` | Token Bearer da conta bot do plugin (usado em `/api/messages`, WebSocket e voz). |
| `BALBURDIA_BOT_USER_ID` | ID de usuario da conta bot do plugin. |
| `BALBURDIA_DATA_DIR` | Diretorio privado gravavel para estado e cache do plugin. |
| `BALBURDIA_CONFIG_JSON` | Configuracao atual descriptografada do plugin em JSON. |
| `BALBURDIA_CALLBACK_PORT` | Porta local onde o servidor HTTP interno do plugin deve escutar. |

### Rotas HTTP Implementadas pelo Plugin

O plugin escuta em `127.0.0.1:$BALBURDIA_CALLBACK_PORT` e expoe:

| Metodo e Rota | Finalidade |
| :--- | :--- |
| `GET /health` | Checagem de saude/prontidao feita pelo servidor. |
| `POST /config` | Recebe o JSON atualizado quando o administrador salva as configuracoes. |
| `POST /event` | Recebe eventos do servidor (ex.: mensagens enviadas nos canais configurados). |
| `POST /interact` | Recebe cliques e selecoes dos cards (`action`, `value`, `user_id`, `channel_id`, `message_id`, `voice_channel_id`). |

### Criando e Atualizando Cards no Chat

Para criar uma mensagem com card:

```http
POST /api/messages?channel_id=<CHANNEL_ID>
Authorization: Bearer <BALBURDIA_BOT_TOKEN>
Content-Type: application/json

{
  "content": "",
  "bot_card": "<string JSON serializada>"
}
```

Para atualizar um card existente:

```http
PUT /api/messages
Authorization: Bearer <BALBURDIA_BOT_TOKEN>
Content-Type: application/json

{
  "id": "<MESSAGE_ID>",
  "content": "",
  "bot_card": "<string JSON serializada>"
}
```

O campo `bot_card` deve conter JSON valido e nao pode ultrapassar **64 KB** (`65536` bytes).

---

## 4. Especificacao `interactive_card` (v1)

### Campos Principais

| Campo | Tipo | Obrigatorio | Descricao |
| :--- | :--- | :--- | :--- |
| `plugin_id` | `string` | Sim | Deve corresponder ao ID do plugin. |
| `kind` | `string` | Sim | Deve ser `"interactive_card"`. |
| `schema_version` | `number` | Recomendado | Usar `1`. |
| `accent_color` | `string` | Nao | Cor hexadecimal (`#RRGGBB`) da faixa lateral do card. Padrao: cor de destaque do tema. |
| `blocks` | `array` | Sim | Lista ordenada de blocos de interface (maximo de **20** blocos por card). |
| `footer` | `LocaleText` | Nao | Rodape opcional exibido na parte inferior. |

### Texto Bilingue (`LocaleText`)

Qualquer campo de texto (`title`, `subtitle`, `content`, `label`, `placeholder`, `footer`, etc.) aceita:

- String simples: `"Reiniciar Servidor"`
- Objeto bilingue: `{ "pt": "Reiniciar Servidor", "en": "Restart Server" }`

### Blocos Suportados

Valores desconhecidos de `type` sao ignorados silenciosamente para que plugins novos nao quebrem servidores Balburdia mais antigos.

| `type` do bloco | Campos | Observacoes |
| :--- | :--- | :--- |
| `header` | `title`, `subtitle?`, `thumbnail?`, `meta?` | Cabecalho com miniatura arredondada opcional e tag monoespacada a direita. |
| `text` | `content`, `muted?` | Paragrafo de texto (`muted: true` usa cor secundaria). |
| `image` | `url`, `alt?` | Imagem responsiva (apenas `https://`, `http://` ou `/api/`). |
| `badges` | `items: [{ label, tone? }]` | Ate 12 selos. `tone`: `blue`, `green`, `red`, `yellow`, `violet`, `neutral`. |
| `divider` | *(nenhum)* | Linha divisoria horizontal sutil. |
| `select` | `action`, `value?`, `placeholder?`, `disabled?`, `options: [{ value, label, description?, disabled? }]` | Dropdown animado no padrao do Bal (maximo de **50** opcoes). Envia `{ action, value }` para `/interact`. |
| `actions` | `buttons: [{ label, action, value?, style?, disabled?, confirm? }]` | Linha com ate **5** botoes. `style`: `primary`, `secondary`, `danger`, `success`. Com `confirm: true`, exige segundo clique ("Confirmar?") antes de chamar `/interact`. |
| `list` | `items: [{ title, subtitle?, thumbnail?, action?, value?, action_label? }]` | Ate **30** linhas estruturadas com miniatura e botao de acao opcional. |

### Resumo de Limites de Seguranca

- Tamanho maximo do payload `bot_card`: **64 KB** (`65536` bytes)
- Maximo de blocos por card: **20**
- Maximo de botoes por bloco `actions`: **5**
- Maximo de opcoes por bloco `select`: **50**
- Maximo de itens por bloco `list`: **30**
- Protocolos permitidos para imagens/miniaturas: `https://`, `http://` ou `/api/` (bloqueia `javascript:`, `data:`, etc.)

### Exemplo Completo de Payload

```json
{
  "plugin_id": "mc-status",
  "kind": "interactive_card",
  "schema_version": 1,
  "accent_color": "#10b981",
  "blocks": [
    {
      "type": "header",
      "title": { "pt": "Servidor Minecraft", "en": "Minecraft Server" },
      "subtitle": { "pt": "Survival principal", "en": "Main survival world" },
      "meta": "6/20"
    },
    {
      "type": "badges",
      "items": [
        { "label": "Online", "tone": "green" },
        { "label": "1.21.4", "tone": "blue" },
        { "label": "TPS 20.0", "tone": "violet" }
      ]
    },
    {
      "type": "text",
      "content": {
        "pt": "Jogadores conectados: Thalison, Zork, Caua",
        "en": "Connected players: Thalison, Zork, Caua"
      },
      "muted": true
    },
    { "type": "divider" },
    {
      "type": "select",
      "action": "select_world",
      "value": "survival",
      "placeholder": { "pt": "Escolher mundo", "en": "Choose world" },
      "options": [
        { "value": "survival", "label": "Survival" },
        { "value": "creative", "label": { "pt": "Criativo", "en": "Creative" } }
      ]
    },
    {
      "type": "actions",
      "buttons": [
        { "label": { "pt": "Atualizar", "en": "Refresh" }, "action": "refresh", "style": "secondary" },
        { "label": { "pt": "Reiniciar", "en": "Restart" }, "action": "restart", "style": "danger", "confirm": true }
      ]
    }
  ],
  "footer": { "pt": "Atualizado agora", "en": "Updated just now" }
}
```
