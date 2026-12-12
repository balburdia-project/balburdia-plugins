[English](README.md) | **Português (Brasil)**

# Balburdia Plugins

Repositório oficial de plugins e catálogo do Marketplace para o Balburdia.

## Estrutura do Repositório

```text
balburdia-plugins/
├── registry.json                  # Catálogo lido pelo Marketplace do Balburdia
├── plugins/
│   └── youtube-music/
│       ├── manifest.json          # Metadados, versão e formulário de configuração na UI
│       ├── icon.svg               # Ícone oficial exibido no Marketplace
│       ├── go.mod
│       └── main.go                # Binário isolado do plugin
└── .github/
    └── workflows/
        └── release-plugins.yml    # Build automático e publicação nos Releases
```

## Como os Plugins Funcionam

- Cada plugin roda como um processo isolado dentro de `/app/data/plugins/<id>/` no servidor Balburdia.
- O administrador instala, atualiza, ativa, desativa e configura tudo diretamente pela aba **Plugins** nas configurações do servidor (sem editar arquivos `.env`).
- Se um plugin falhar ou for reiniciado, o chat e o sistema de voz do Balburdia continuam funcionando normalmente.
