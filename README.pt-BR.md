[English](README.md) | **Português (Brasil)**

# Balburdia Plugins

Repositório oficial de plugins e catálogo do Marketplace para o Balburdia.

## Plugins Disponíveis

| Plugin | ID | Versão | Descrição |
| :--- | :--- | :--- | :--- |
| **[Balburdia Music](plugins/youtube-music/README.md)** | `youtube-music` | `0.3.5` | Reprodutor multi-fonte de músicas e playlists em tempo real com suporte a YouTube, YouTube Music, Spotify, Deezer, Apple Music, SoundCloud, Bandcamp e streams diretos de áudio / rádios online. Inclui embaralhar em 1 clique, mover para o topo (`#1`), gerenciamento completo da fila e troca ao vivo opcional de faixa de áudio e legendas. |
| **[Balburdia Watch](plugins/balburdia-watch/README.md)** | `balburdia-watch` | `0.1.16` | Plugin independente não oficial para assistir filmes, séries e animes na sala de voz diretamente do seu próprio servidor Jellyfin. Inclui preview com sinopse dentro da interface, reprodução aleatória, filtro automático de qualidade por filme (`480p` até `4K Alta`), troca ao vivo de áudio/legenda e transcodificação opcional por GPU (`nvenc`, `vaapi`, `qsv`) com fallback automático para CPU. |

## Estrutura do Repositório

```text
balburdia-plugins/
├── PLUGIN_DEVELOPMENT.md          # Guia completo de desenvolvimento e interactive_card v1 (EN)
├── PLUGIN_DEVELOPMENT.pt-BR.md    # Guia completo de desenvolvimento e interactive_card v1 (PT-BR)
├── registry.json                  # Catálogo lido pelo Marketplace do Balburdia
├── plugins/
│   ├── youtube-music/
│   │   ├── README.md              # Fontes suportadas, configuração e guia de cookies.txt
│   │   ├── manifest.json          # Metadados, versão e formulário de configuração na UI
│   │   ├── icon.jpg               # Ícone oficial exibido no Marketplace
│   │   ├── go.mod
│   │   ├── main.go                # Binário isolado do plugin
│   │   ├── sources.go             # Resolvers multi-fonte e matching inteligente no YouTube
│   │   └── voice_player.go        # Player WebRTC de áudio/vídeo e cache de stream
│   └── balburdia-watch/
│       ├── README.md              # Perfis de qualidade (480p-4K), configuração e guia de transcode GPU/CPU
│       └── ...                    # Plugin de watch-party via Jellyfin
└── .github/
    └── workflows/
        └── release-plugins.yml    # Build automático e publicação nos Releases
```

## Como os Plugins Funcionam

- Cada plugin roda como um processo isolado dentro de `/app/data/plugins/<id>/` no servidor Balburdia.
- O administrador instala, atualiza, ativa, desativa e configura tudo diretamente pela aba **Plugins** nas configurações do servidor (sem editar arquivos `.env`).
- Se um plugin falhar ou for reiniciado, o chat e o sistema de voz do Balburdia continuam funcionando normalmente.

## Cards Interativos Declarativos (`interactive_card` v1)

Plugins de terceiros podem criar interfaces ricas no chat sem alterar o código do `balburdia-server`, enviando um JSON com `"kind": "interactive_card"` e `"schema_version": 1`.

Blocos suportados (tipos desconhecidos são ignorados para compatibilidade futura):

- `header`: miniatura opcional, título, subtítulo e tag/meta.
- `text`: parágrafo de texto (`muted` opcional).
- `image`: imagem responsiva (apenas `https://`, `http://` ou `/api/`).
- `badges`: selos coloridos (`blue`, `green`, `red`, `yellow`, `violet`, `neutral`).
- `divider`: separador visual.
- `select`: dropdown animado no padrão do Bal que envia `{ action, value }` para `/api/plugins/<id>/interact`.
- `actions`: linha com até 5 botões (`primary`, `secondary`, `danger`, `success`) com confirmação em dois cliques opcional (`confirm`).
- `list`: lista de itens com miniatura, subtítulo e botão de ação opcional.

Campos de texto aceitam string simples ou objeto bilíngue (`{ "pt": "...", "en": "..." }`).

Para o contrato completo de execução (variáveis de ambiente, callbacks HTTP, limites de segurança e exemplo JSON), veja **[PLUGIN_DEVELOPMENT.pt-BR.md](PLUGIN_DEVELOPMENT.pt-BR.md)**.
