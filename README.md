**English** | [Português (Brasil)](README.pt-BR.md)

# Balburdia Plugins

Official plugin repository and Marketplace catalog for Balburdia.

## Repository Structure

```text
balburdia-plugins/
├── registry.json                  # Catalog read by the Balburdia Marketplace
├── plugins/
│   └── youtube-music/
│       ├── manifest.json          # Metadata, version, and UI configuration form
│       ├── icon.svg               # Official icon displayed in the Marketplace
│       ├── go.mod
│       └── main.go                # Isolated plugin binary
└── .github/
    └── workflows/
        └── release-plugins.yml    # Automated build and publishing to Releases
```

## How Plugins Work

- Each plugin runs as an isolated process inside `/app/data/plugins/<id>/` on the Balburdia server.
- Administrators install, update, enable, disable, and configure everything directly from the **Plugins** tab in server settings (without editing `.env` files).
- If a plugin fails or restarts, Balburdia chat and voice continue working normally.
