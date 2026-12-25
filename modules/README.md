# Modules Overview

This repository contains separate modules for distributed deployment.

## Modules

1. `public-web`
- Public website module
- Static pages served by Nginx

2. Root app
- Internal Verwaltung App
- Business logic, admin interface, backup/import tools

## Run All Modules

Before the first start:

- `public-web` needs a TLS certificate in `modules/public-web/certs/` (`fullchain.pem`, `privkey.pem`), otherwise Nginx exits immediately.
- Impressum, Datenschutz, Kontakt and the login link are placeholders and must be filled in before the site goes public.

Details: [public-web/README.md](public-web/README.md). Without certificate only the Verwaltung App can be started: append `verwaltung-app` to the command.

From repository root:

```bash
docker compose -f docker-compose.modular.yml up --build
```

## Network Separation

- `internal` network: Verwaltung App
- `public` network: Public Webpage
