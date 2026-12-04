# baseforge-rest

API REST générée à partir du schéma Postgres, avec respect des politiques RLS.

Fait partie de Baseforge, une plateforme backend-as-a-service open source. Vue d'ensemble des services : `baseforge-docs/architecture.md`.

## Lancer

```bash
make build && ./bin/rest
```

Écoute sur le port 8002 par défaut (variable `PORT` pour le changer). Sonde de vie : `GET /healthz`.

## Vérifier

```bash
make check
```

Lance golangci-lint, les tests (avec le détecteur de race) puis la compilation.
