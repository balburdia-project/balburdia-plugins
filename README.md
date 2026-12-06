# Balburdia Plugins

Repositorio oficial de plugins e catalogo do Marketplace para o Balburdia.

## Estrutura do Repositorio

```text
balburdia-plugins/
├── registry.json                  # Catalogo lido pelo Marketplace do Balburdia
├── plugins/
│   └── youtube-music/
│       ├── manifest.json          # Metadados, versao e formulario de configuracao na UI
│       ├── icon.svg               # Icone oficial exibido no Marketplace
│       ├── go.mod
│       └── main.go                # Binario isolado do plugin
└── .github/
    └── workflows/
        └── release-plugins.yml    # Build automatico e publicacao nos Releases
```

## Como os Plugins Funcionam

- Cada plugin roda como um processo isolado dentro de `/app/data/plugins/<id>/` no servidor Balburdia.
- O administrador instala, atualiza, ativa, desativa e configura tudo diretamente pela aba **Plugins** nas configuracoes do servidor (sem editar arquivos `.env`).
- Se um plugin falhar ou for reiniciado, o chat e o sistema de voz do Balburdia continuam funcionando normalmente.
