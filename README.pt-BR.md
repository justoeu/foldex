# Foldex

<p align="right"><sub><a href="./README.md">🇺🇸 English</a> · <strong>🇧🇷 Português</strong></sub></p>

<p align="center">
  <img src="docs/assets/login.png" alt="Login do Foldex — Welcome back, e-mail e senha, bandeiras de idioma" width="100%"/>
</p>

<p align="center">
  <img src="docs/assets/home-empty.png" alt="Home do Foldex — biblioteca vazia, sidebar de tags, busca, Nova pasta / Novo link" width="100%"/>
</p>

Gerenciador de bookmarks self-hosted: **tags (M:N)**, **pastas aninháveis**, cliques via `/go/{slug}`, previews visuais, **notas** em rich-text, **detecção de mudança + Web Push** opcional e backup ZIP. Roda na sua máquina (Postgres + RustFS + Go + React). UI em **en / pt / es**.

> Stack: **Go 1.27.5 (Chi · pgx) · PostgreSQL 18.7 · RustFS 1.1.0 · Vite 8 + React 19 + TypeScript 7.1 + bun 1.5**. Invariantes: [`CLAUDE.md`](CLAUDE.md).

---

## Quickstart

```bash
make up              # puxa justoeu/foldex-{backend,web}:latest
make migrate-up      # migrations SQL
make seed            # dados de exemplo (opcional)
open https://localhost:9444
```

`make up` e `make db-up` executam `make env` automaticamente, gerando credenciais do Postgres e RustFS no `.env` (modo `0600`, gitignored) sem imprimi-las. Chamadas diretas ao Compose precisam de `POSTGRES_PASSWORD`: não há fallback para senha conhecida. Volumes existentes mantêm sua senha; faça a rotação no Postgres e atualize os clientes em conjunto. Previews bloqueiam endereços privados/loopback por padrão. Use `PREVIEW_STRICT_SSRF=0` somente para previews de intranet de usuários confiáveis; screenshots e Web Push continuam limitados à internet pública. A primeira visita é a tela de **setup** (criar o admin); depois, **login**.

**Upgrade de um volume existente:** antes de atualizar, confirme que o `.env` contém explicitamente a senha aceita pelo Postgres. Instalações antigas podem não ter a linha `POSTGRES_PASSWORD` e depender do fallback `foldex` removido. Nesse caso, `POSTGRES_PASSWORD=foldex` temporariamente preserva o acesso; faça a rotação do papel do banco e de todos os clientes para um segredo novo assim que possível. Não deixe a linha vazia, gere uma substituta ou apague o volume esperando que a senha do banco existente mude. Se usa previews de intranet, defina `PREVIEW_STRICT_SSRF=0` explicitamente antes do upgrade. Essas mudanças de configuração exigem **release major** quando publicadas.

HTTPS em `:9444` usa mkcert no dev — ver [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md). Pin de release: `FOLDEX_VERSION` no `.env`. Build local: `make up-build`.

A carga é manual e fica fora do CI. [`load/k6/README.md`](load/k6/README.md) descreve cada fluxo e o comando (`make load-k6 FLOW=smoke`). No terminal, o script pode criar, reutilizar e apagar um usuário de teste local.

## O que vem

- Links e notas no mesmo grid (tags, pastas, pin, busca)
- Sidebar "Navegar" com abas **Pastas | Tags** — árvore de pastas (pastas com senha ficam ocultas), um clique entra na pasta; cada aba é dona das suas ações
- Previews OG / favicon / screenshot
- Senha por pasta e senha master de recuperação, na mesma tela em abas separadas
- A atividade da conta é paginada (25, 50 ou 100). Os últimos três dias começam abertos; os mais antigos ficam recolhidos
- Import/export: Netscape HTML, JSON, ZIP completo (DB + imagens)
- Extensão MV3 + paleta (`⌥K`)
- Multi-usuário (sessão, 2FA, Google, RBAC) — ligado por padrão
- Backups agendados fora da máquina (dump, drill de restauração, espelho de objetos, ZIPs por usuário) — artefatos baixáveis pelo owner da instância, opt-in

Bookmark nativo basta para poucas dezenas de links num único browser. Foldex vale a pena com acesso cross-browser, telemetria e organização em duas dimensões.

## Smoke test

Qualidade de código: pushes na `main` executam testes com cobertura e enviam os relatórios da mesma execução ao [SonarQube](https://sonarqube.justoeu.cloud/dashboard?id=foldex). Os checks de PR continuam ativos; releases de imagens continuam manuais. Veja [configuração e diagnóstico do CI](docs/SONARQUBE.md).

Contas ligadas. Crie um token em **Settings → API tokens**:

```bash
AUTH="Authorization: Bearer fx_1_seu-token"
curl -s localhost:9089/healthz
curl -s -X POST localhost:9089/api/tags -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name":"jira","color":"#1f6feb"}'
open https://localhost:9444
```

Mais fluxos (notas, unlock de pasta, backup): [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).

## Extensão Chrome

A extensão MV3 salva a página atual direto na sua biblioteca (título, pasta, tags, screenshot). Ela autentica com um token de API de **Settings → API tokens** — cada conta mantém exatamente um token ativo; use **Rotacionar** para trocá-lo.

- **Download:** administradores baixam o zip na área de administração (`GET /api/admin/addon/download`, versão no header `X-Addon-Version`). Um binário construído sem o bundle responde `503 addon_not_built` nessa rota.
- **Fonte:** o addon é desenvolvido em um projeto separado, `foldex-addon/`, clonado ao lado deste repo (`FOLDEX_ADDON_DIR` sobrescreve). `make extension` importa o zip deterministicamente para o embed do backend e recusa se as versões divergirem; `make -C backend build` depende dele.
- **Instalação:** extraia o zip, abra `chrome://extensions`, ative **Developer mode**, **Load unpacked**, aponte para a pasta extraída.
- **Testes:** rodam dentro do projeto do addon (`npm test`); o CI valida que o embed commitado bate com a versão do app (freshness gate).

## Atalhos

| Atalho | Ação |
|---|---|
| `⌥K` | Paleta de comandos |
| `⌥N` / `⌥F` / `⌥M` | Novo link / pasta / nota |
| `⌘V` / `Ctrl+V` | Colar URL → diálogo de link |
| `Esc` | Fechar modal / sair da pasta |

## Layout

| Path | O quê |
|---|---|
| `backend/` | API Go, workers |
| `web/` | SPA React |
| `docs/` | Visão, arquitetura, SDDs |

## Docs

- [Visão](docs/VISION.md) · [Arquitetura](docs/ARCHITECTURE.md) · [Auth / RBAC](docs/SDD-AUTH-RBAC.md)
- [Backup ZIP](docs/SDD-BACKUP-RESTORE.md) · [Backups operacionais](docs/SDD-OPS-BACKUP.md)
- [Senha de pasta](docs/SDD-FOLDER-MASTER-PASSWORD.md) · [E-mail](docs/SDD-EMAIL-ASYNC.md)
- Extensão: projeto separado `foldex-addon/` (irmão deste repo)

## Licença

[MIT](LICENSE) © 2026 Valmir Justo.
