# Apex Payments API

API HTTP para **criar e consultar transações de pagamento**, integrada a um gateway de pagamentos em ambiente de testes. Desenvolvida como desafio técnico para a vaga de Desenvolvedor Back-end Júnior.

## Objetivo

Expor uma API simples e consistente para uma loja virtual registrar cobranças (PIX, cartão de crédito ou boleto), acompanhar o status de cada uma e mantê-lo sincronizado com o provedor de pagamento, sem duplicar transações.

## Tecnologias

| | |
|---|---|
| Linguagem | Go 1.23 |
| HTTP | `net/http` da biblioteca padrão (roteamento por método/path do Go 1.22+) |
| Banco | PostgreSQL 17 com [pgx](https://github.com/jackc/pgx) e SQL puro parametrizado |
| Documentação | OpenAPI 3 + Swagger UI |
| Logs | `log/slog` em JSON |
| Execução | Docker (imagem distroless, ~20 MB, usuário não-root) + Docker Compose |

## Arquitetura

Hexagonal (Ports & Adapters). O núcleo define interfaces (portas) e não conhece detalhes de HTTP, banco ou provedor.

```
cmd/api/                 composição: lê config, conecta adapters e sobe o servidor
internal/
  domain/                entidade Payment, status, transições válidas e portas
  service/               casos de uso: criar, consultar, listar, sincronizar
  gateway/fake/          adapter de gateway simulado (desenvolvimento)
  repository/postgres/   adapter de persistência
  http/                  adapter de entrada: rotas, validação, erros, Swagger
  config/                variáveis de ambiente
migrations/              SQL embutido no binário, aplicado na inicialização
```

Fluxo de dependências: `http → service → domain ← (postgres, gateway)`.

**Por que hexagonal:** o gateway de pagamento é a parte mais sujeita a mudança (o desafio permite dois provedores). Com a porta `PaymentGateway`, trocar de provedor é escrever um novo adapter e mudar a variável `PAYMENT_GATEWAY`, sem tocar na regra de negócio. Também permite testar os casos de uso sem rede nem banco.

## Integração de pagamentos

> **Status:** o adapter do provedor real (Juntos Se Faz) está em desenvolvimento. Enquanto isso, a API roda com o adapter `fake`, que implementa a mesma interface e simula o ciclo de vida de uma cobrança no sandbox.

### Fluxo

1. `POST /payments` valida o corpo e, se houver `Idempotency-Key` já usada, devolve o pagamento original (`200`).
2. A transação é persistida **primeiro**, com status `PENDING`. A `Idempotency-Key` é `UNIQUE` no banco: se duas requisições iguais chegarem ao mesmo tempo, só uma passa e a outra recebe o pagamento já criado. Assim o gateway é cobrado no máximo uma vez.
3. O serviço cria a cobrança no gateway e salva o `external_id` (e o código PIX, quando aplicável) (`201`). Se o gateway falhar, o pagamento fica `FAILED` e a API retorna `502`; nenhuma cobrança fica sem registro local.
4. O status é atualizado de duas formas:
   - **Webhook** `POST /webhooks/payments`: o provedor notifica a mudança (fluxo principal);
   - **Sincronização** `POST /payments/{id}/sync`: a API consulta o gateway (útil se um webhook se perder).
5. Toda mudança de status respeita a máquina de estados abaixo; transições inválidas retornam `409`.

```
PENDING ──► PAID ──► REFUNDED
   ├──────► FAILED
   └──────► CANCELED
```

### Webhooks

- **Autenticação:** header `X-Webhook-Token`, comparado em tempo constante com `WEBHOOK_SECRET` (evita timing attacks). Sem token válido: `401`.
- **Idempotência:** cada `event_id` é gravado em `webhook_events` **na mesma transação** que a mudança de status. Se a atualização falhar, nada é gravado e o provedor pode reenviar com segurança; reenvios do mesmo evento retornam `{"result":"duplicate"}`.
- **Eventos fora de ordem:** uma transição não permitida (ex.: `PENDING` chegando depois de `PAID`) é ignorada com `{"result":"ignored"}` e `200`, para o provedor não ficar reenviando um evento obsoleto.
- **Concorrência:** o `UPDATE` só é aplicado se o status atual ainda for o lido (lock otimista).

Falhas do provedor retornam `502 GATEWAY_ERROR`, sem expor detalhes internos ao cliente (o erro completo vai para o log).

## Como executar

Pré-requisito: Docker com Docker Compose.

```bash
git clone https://github.com/cristianoliveira30/apex-payments.git
cd apex-payments
cp .env.example .env        # ajuste a senha do banco
docker compose up -d --build
```

A API sobe em `http://localhost:8080`. O banco é criado pelo Compose e as migrations são aplicadas automaticamente na inicialização.

### Variáveis de ambiente

| Variável | Descrição | Padrão |
|---|---|---|
| `PORT` | Porta HTTP exposta | `8080` |
| `PAYMENT_GATEWAY` | Adapter de pagamento (`fake`) | `fake` |
| `WEBHOOK_SECRET` | Segredo compartilhado com o provedor para autenticar webhooks (mín. 16 caracteres) | — |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` | Credenciais do Postgres (o Compose monta a `DATABASE_URL` com elas) | — |
| `DATABASE_URL` | String de conexão, se rodar a API fora do Compose | — |

O `.env` está no `.gitignore`; nenhum segredo é versionado.

## Documentação da API (Swagger)

Swagger UI: **http://localhost:8080/docs/**. Especificação: `/docs/openapi.yaml`.

| Método | Rota | Descrição |
|---|---|---|
| `GET` | `/health` | Health check |
| `POST` | `/payments` | Cria um pagamento (aceita header `Idempotency-Key`) |
| `GET` | `/payments` | Lista com filtro `status` e paginação `limit`/`offset` |
| `GET` | `/payments/{id}` | Consulta um pagamento |
| `POST` | `/payments/{id}/sync` | Sincroniza o status com o gateway |
| `POST` | `/webhooks/payments` | Recebe notificação de status do provedor (header `X-Webhook-Token`) |

Exemplo:

```bash
curl -X POST localhost:8080/payments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: pedido-123' \
  -d '{"amount_cents":4990,"method":"PIX","description":"Pedido #123","customer_name":"Maria Silva","customer_email":"maria@example.com"}'
```

Valores são sempre em **centavos inteiros**, para evitar erros de ponto flutuante.

## Testes

Os testes não precisam de banco nem de rede: usam o repositório em memória (`internal/repository/memory`) e o gateway fake, que implementam as mesmas portas dos adapters reais.

```bash
go test -cover ./...
# sem Go instalado:
docker run --rm -v "$PWD":/src -w /src golang:1.23-alpine go test -cover ./...
```

Cobertura: máquina de estados, validação, idempotência (incluindo 20 requisições simultâneas com a mesma chave gerando uma única cobrança), falha do gateway (pagamento fica `FAILED`), sincronização com status desatualizado, webhook (aplicado, duplicado, fora de ordem, autenticação) e códigos HTTP (400, 401, 404, 422).

### Testes de integração (Postgres)

Rodam apenas quando `DATABASE_URL` está definida (sem ela, são ignorados). Verificam que a chave de idempotência duplicada é detectada e que a transação do webhook faz rollback do evento quando a mudança de status falha. Com o Compose rodando:

```bash
docker compose up -d
set -a; . ./.env; set +a
docker run --rm --network apex-payments_default -v "$PWD":/src -w /src \
  -e DATABASE_URL="postgres://$POSTGRES_USER:$POSTGRES_PASSWORD@db:5432/$POSTGRES_DB?sslmode=disable" \
  golang:1.23-alpine go test ./internal/repository/postgres/
```

## Uso de Inteligência Artificial

Usei o **Claude Code** (Anthropic) como assistente durante todo o desenvolvimento:

| Etapa | Como a IA foi usada |
|---|---|
| Leitura do desafio | Resumo dos requisitos e dos critérios de avaliação |
| Escolha de stack e arquitetura | Comparação entre linguagens (Go, Java, C#, Python) e entre arquitetura em camadas e hexagonal. A decisão final foi minha. |
| Projeto base | Análise de um projeto de integração com Asaas (TypeScript) de um colega, usado com autorização dele como referência de modelagem de estados, idempotência e webhooks |
| Código | Geração do esqueleto (domínio, serviço, repositório, handlers HTTP, Dockerfile, Compose e OpenAPI), do webhook idempotente e dos testes automatizados |
| Documentação | Rascunho deste README |

**Revisão e validação:** revisei o código gerado e validei com `go vet`, `gofmt`, a suíte de testes automatizados e testes manuais via curl e Swagger UI contra a API rodando no Docker (criação, idempotência, validação 422, listagem com filtro). Entendo e sei explicar as decisões técnicas do projeto.
