[English](README.md) | **Português (Brasil)**

# Balburdia Plugins

Repositório oficial de plugins e catálogo do Marketplace para o Balburdia.

## Plugins Disponíveis

| Plugin | ID | Versão | Descrição |
| :--- | :--- | :--- | :--- |
| **[Balburdia Music](plugins/youtube-music/README.md)** | `youtube-music` | `0.3.3` | Reprodutor multi-fonte de músicas e playlists em tempo real com suporte a YouTube, YouTube Music, Spotify, Deezer, Apple Music, SoundCloud, Bandcamp e streams diretos de áudio / rádios online. Inclui embaralhar em 1 clique, mover para o topo (`#1`), gerenciamento completo da fila e troca ao vivo opcional de faixa de áudio e legendas. |
| **Balburdia Watch** | `balburdia-watch` | `0.1.13` | Plugin independente não oficial para assistir filmes e séries na sala de voz diretamente do seu próprio servidor Jellyfin. |

## Estrutura do Repositório

```text
balburdia-plugins/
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
│       └── ...                    # Plugin de watch-party via Jellyfin
└── .github/
    └── workflows/
        └── release-plugins.yml    # Build automático e publicação nos Releases
```

## Como os Plugins Funcionam

- Cada plugin roda como um processo isolado dentro de `/app/data/plugins/<id>/` no servidor Balburdia.
- O administrador instala, atualiza, ativa, desativa e configura tudo diretamente pela aba **Plugins** nas configurações do servidor (sem editar arquivos `.env`).
- Se um plugin falhar ou for reiniciado, o chat e o sistema de voz do Balburdia continuam funcionando normalmente.
