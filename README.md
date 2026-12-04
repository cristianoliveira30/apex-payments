# Apex Payments API

API HTTP para **criar e consultar transações de pagamento**, integrada ao gateway **Juntos Se Faz** em ambiente de staging. Desenvolvida como desafio técnico para a vaga de Desenvolvedor Back-end Júnior.

## Objetivo

Expor uma API simples e consistente para uma loja virtual registrar cobranças (PIX, cartão de crédito ou boleto), acompanhar o status de cada uma e mantê-lo sincronizado com o provedor de pagamento, **sem nunca cobrar duas vezes** e sem perder o rastro de nenhuma cobrança.

## Sumário

- [Como executar](#como-executar)
- [Endpoints e Swagger](#endpoints-e-swagger)
- [Arquitetura](#arquitetura)
- [Fluxo de pagamento](#fluxo-de-pagamento)
- [Decisões técnicas](#decisões-técnicas)
- [Testes](#testes)
- [Limitações conhecidas](#limitações-conhecidas)
- [Uso de Inteligência Artificial](#uso-de-inteligência-artificial)

---

## Como executar

Pré-requisito: Docker com Docker Compose.

```bash
git clone https://github.com/cristianoliveira30/apex-payments.git
cd apex-payments
cp .env.example .env        # ajuste senhas e, para usar o gateway real, o JSF_TOKEN
docker compose up -d --build
```

A API sobe em `http://localhost:8080`. O Postgres é criado pelo Compose e as migrations rodam automaticamente na inicialização.

### Variáveis de ambiente

| Variável | Descrição | Padrão |
|---|---|---|
| `PORT` | Porta HTTP exposta | `8080` |
| `PAYMENT_GATEWAY` | `juntosefaz` (API de staging) ou `fake` (simulação local, sem rede) | `fake` |
| `JSF_BASE_URL` | URL base da API Juntos Se Faz | `https://www.juntosefaz.com.br/gateway/api/v1` |
| `JSF_TOKEN` | Token de staging, obtido em `/gateway/conta`. Obrigatório com `PAYMENT_GATEWAY=juntosefaz` | — |
| `WEBHOOK_SECRET` | Segredo compartilhado para autenticar webhooks (mín. 16 caracteres) | — |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` | Credenciais do Postgres; o Compose monta a `DATABASE_URL` com elas | — |
| `DATABASE_URL` | String de conexão, se rodar a API fora do Compose | — |

A API **não sobe** se faltar uma variável obrigatória (falha na inicialização, não na primeira requisição). O `.env` está no `.gitignore`; nenhum segredo é versionado.

## Endpoints e Swagger

Swagger UI: **http://localhost:8080/docs/** · Especificação: `/docs/openapi.yaml`

| Método | Rota | Descrição |
|---|---|---|
| `GET` | `/health` | Health check |
| `POST` | `/payments` | Cria um pagamento (aceita header `Idempotency-Key`) |
| `GET` | `/payments` | Lista com filtro `status` e paginação `limit`/`offset` |
| `GET` | `/payments/{id}` | Consulta um pagamento |
| `POST` | `/payments/{id}/sync` | Consulta o status no gateway e atualiza localmente |
| `POST` | `/payments/{id}/cancel` | Cancela um pagamento `PENDING` (corpo opcional `{"reason": "..."}`) |
| `POST` | `/payments/{id}/refund` | Estorna um pagamento `PAID` (corpo opcional `{"reason": "..."}`) |
| `POST` | `/webhooks/payments` | Recebe notificação de status (header `X-Webhook-Token`) |

```bash
curl -X POST localhost:8080/payments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: pedido-123' \
  -d '{"amount_cents":4990,"method":"PIX","description":"Pedido #123","customer_name":"Maria Silva","customer_email":"maria@example.com"}'
```

---

## Arquitetura

**Hexagonal (Ports & Adapters).** O núcleo (domínio + casos de uso) define interfaces — as *portas* — e não conhece HTTP, Postgres nem o provedor de pagamento. Cada detalhe externo é um *adapter* que implementa uma porta.

```
                    ┌──────────────────────────────────────┐
  HTTP  ──────────► │  internal/http   (adapter de entrada) │
                    └──────────────┬───────────────────────┘
                                   ▼
                    ┌──────────────────────────────────────┐
                    │  internal/service  (casos de uso)     │
                    │  internal/domain   (regras + portas)  │
                    └───────┬──────────────────────┬───────┘
              PaymentRepository              PaymentGateway
                    ▼                              ▼
       repository/postgres            gateway/juntosefaz
       repository/memory (testes)     gateway/fake (local)
```

```
cmd/api/                   composição: lê config, escolhe adapters, sobe o servidor
internal/
  domain/                  Payment, status, máquina de estados, erros e portas
  service/                 criar, consultar, listar, sincronizar, processar webhook
  gateway/juntosefaz/      adapter da API Juntos Se Faz v1
  gateway/fake/            adapter simulado, para desenvolvimento sem rede
  repository/postgres/     persistência com SQL puro
  repository/memory/       persistência em memória, para testes
  http/                    rotas, validação de entrada, mapeamento de erros, Swagger
  config/                  variáveis de ambiente
migrations/                SQL embutido no binário
```

A regra de dependência é uma só: **tudo aponta para `domain`**. `service` não importa `postgres` nem `juntosefaz`; quem liga as peças é só o `main.go`.

## Fluxo de pagamento

1. **Validação** — `POST /payments` valida o corpo (valor, método, nome, e-mail). Erro → `422` com a mensagem de cada campo.
2. **Idempotência** — se a `Idempotency-Key` já existe, devolve o pagamento original (`200`).
3. **Persistência primeiro** — grava o pagamento como `PENDING`. A chave é `UNIQUE` no banco: se duas requisições iguais chegam juntas, só uma passa; a outra recebe o pagamento já criado.
4. **Cobrança no gateway** — chama `POST /payments` do Juntos Se Faz e salva o `id` externo e o código PIX (`201`).
5. **Atualização de status** — por **webhook** (`POST /webhooks/payments`) ou por **sincronização** (`POST /payments/{id}/sync`).
6. **Cancelamento e estorno** — `POST /payments/{id}/cancel` e `/refund` chamam as rotas de mesmo nome do provedor. A transição é **validada localmente antes** de chamar o gateway (a API de staging não valida estado anterior), e o status local só muda se o provedor confirmar o status esperado. Se o provedor falhar, o pagamento fica como estava.

| Rota da API | Rota no Juntos Se Faz |
|---|---|
| `POST /payments` | `POST /payments` |
| `POST /payments/{id}/sync` | `GET /payments/:id` |
| `POST /payments/{id}/cancel` | `POST /payments/:id/cancel` |
| `POST /payments/{id}/refund` | `POST /payments/:id/refund` |

Máquina de estados (qualquer outra transição é recusada):

```
PENDING ──► PAID ──► REFUNDED
   ├──────► FAILED
   └──────► CANCELED
```

Mapeamento de status do provedor:

| Juntos Se Faz | Interno |
|---|---|
| `pending`, `processing`, `authorized` | `PENDING` |
| `approved`, `paid`, `captured`, `confirmed` | `PAID` |
| `declined`, `failed`, `expired` | `FAILED` |
| `cancelled`, `canceled` | `CANCELED` |
| `refunded` | `REFUNDED` |
| qualquer outro | **erro** (não adivinha) |

---

## Decisões técnicas

### Linguagem: Go

Considerei Go, Java (Spring Boot), C# (.NET) e Python (FastAPI).

- **Desempenho e consumo** próximos de Java/C#, com bem menos código e memória.
- **Binário único estático**: a imagem Docker final tem ~20 MB (distroless, sem shell, usuário não-root), contra centenas de MB de uma JVM.
- **Concorrência nativa** (goroutines), útil para servidor HTTP e para os testes de requisições simultâneas.
- **Biblioteca padrão completa**: servidor HTTP com roteamento, JSON, logs estruturados e cliente HTTP sem dependências externas.
- Java seria a escolha "de mercado" em pagamentos, mas a quantidade de configuração não compensa num escopo deste tamanho; Python escreve mais rápido, mas perde em desempenho.

### Dependências mínimas

A única dependência de produção é o driver **pgx** (Postgres). Roteamento, JSON, logs e HTTP vêm da biblioteca padrão. Menos dependências = menos superfície de ataque e menos coisas para atualizar.

### Arquitetura: hexagonal em vez de camadas simples

O projeto usado como referência (integração com Asaas, de um colega) usa camadas, mas o serviço depende direto da classe do provedor. Apliquei **inversão de dependência na integração** porque o gateway é exatamente a parte que mais muda:

- o desafio permite dois provedores; trocar é escrever um adapter e mudar `PAYMENT_GATEWAY`;
- deu para desenvolver e testar tudo com o adapter `fake` antes de ter o token de staging;
- os testes dos casos de uso rodam sem rede e sem banco.

Em Go isso é barato: interfaces são implícitas e pequenas, sem framework de injeção de dependência.

### Banco: PostgreSQL com SQL puro

- **Postgres** pela confiabilidade transacional e pelas restrições (`UNIQUE`, `CHECK`) que garantem consistência mesmo se o código errar.
- **SQL puro parametrizado** (sem ORM): as queries são poucas e simples, ficam explícitas, e parâmetros `$1` eliminam SQL injection.
- **Migrations embutidas no binário** (`go:embed`) e aplicadas na inicialização; são idempotentes (`IF NOT EXISTS`).

### Dinheiro em centavos inteiros

Internamente e na API, valores são `amount_cents` (inteiro). Ponto flutuante não representa 0,10 exatamente, e erros de arredondamento em dinheiro são inaceitáveis. O provedor espera decimal (`39.9`); a conversão é feita **por formatação de texto** (`4990 → "49.90"`), nunca por divisão em float.

### Idempotência e concorrência

| Problema | Solução |
|---|---|
| Cliente reenvia `POST /payments` (timeout, clique duplo) | Header `Idempotency-Key`; a mesma chave devolve o pagamento original |
| Duas requisições iguais **ao mesmo tempo** | Grava no banco **antes** de chamar o gateway; o `UNIQUE` decide quem vence. Testado com 20 requisições simultâneas → 1 cobrança |
| Provedor reenvia o mesmo webhook | `event_id` gravado em `webhook_events` na **mesma transação** da mudança de status |
| Duas atualizações de status simultâneas | Lock otimista: `UPDATE ... WHERE status = <status lido>`; se outro mudou antes, nada é sobrescrito |
| Evento antigo chega depois de um novo (`PENDING` após `PAID`) | Transição inválida é ignorada (`result: ignored`), sem erro |

### Tratamento de erros

Princípio: **cada camada fala a sua língua, e o cliente recebe um erro estável e útil sem detalhes internos.**

1. **Domínio** define erros semânticos: `ErrNotFound`, `ErrInvalidTransition`, `ErrGateway`, `ErrDuplicateKey`, `ErrDuplicateEvent` e `ValidationError` (com a mensagem de cada campo).
2. **Adapters** traduzem para esses erros. O Postgres converte a violação de `UNIQUE` (código `23505`) em `ErrDuplicateKey`; o adapter do gateway devolve um `APIError` tipado com o status HTTP do provedor e o método `Retryable()`.
3. **Serviço** embrulha falhas do provedor com `%w`, preservando o tipo original (`ErrGateway` + `APIError`).
4. **HTTP** converte o erro em resposta num único lugar (`handleErr`), sempre no mesmo formato:

```json
{ "error": { "code": "VALIDATION_ERROR", "message": "invalid fields", "fields": { "amount_cents": "must be between 1 and 100000000" } } }
```

| Situação | HTTP | `code` |
|---|---|---|
| JSON malformado, campo desconhecido, id/filtro inválido | `400` | `INVALID_JSON` / `INVALID_ID` / `INVALID_QUERY` |
| Token de webhook ausente ou errado | `401` | `UNAUTHORIZED` |
| Pagamento não encontrado | `404` | `NOT_FOUND` |
| Status mudou por outra requisição no meio da operação | `409` | `INVALID_TRANSITION` |
| Regra de validação de campo | `422` | `VALIDATION_ERROR` |
| Provedor recusou ou falhou de forma permanente (401, 422 dele, resposta inválida) | `502` | `GATEWAY_ERROR` |
| Provedor **temporariamente** fora (429, 5xx, ex.: fora do horário de staging) | `503` + `Retry-After` | `GATEWAY_UNAVAILABLE` |
| Qualquer outro | `500` | `INTERNAL_ERROR` |

Decisões ligadas a erros:

- **Status desconhecido do provedor é erro, não palpite.** Marcar como `PAID` por engano é pior do que falhar de forma visível.
- **Sem retry automático no `POST` ao provedor.** A API do Juntos Se Faz não tem chave de idempotência; repetir uma criação que expirou poderia gerar cobrança dupla. O `503` com `Retry-After` devolve a decisão ao cliente, que reenvia com a mesma `Idempotency-Key`.
- **Timeout de 10 s** em toda chamada ao provedor; servidor HTTP com timeouts de leitura/escrita para não ficar preso a clientes lentos.
- **Detalhes ficam no log, não na resposta.** O erro completo do provedor vai para o log estruturado (JSON via `slog`); o cliente recebe só o código estável.
- **Falha na inicialização é fatal.** Config faltando ou migration falhando derruba o processo na hora, em vez de subir uma API quebrada.

### Segurança

- Segredos só em variáveis de ambiente; `.env` fora do Git; `.env.example` sem valores reais.
- Webhook autenticado por token comparado em **tempo constante** (`crypto/subtle`), evitando ataques de tempo.
- Corpo das requisições limitado a 64 KB; campos desconhecidos recusados; ids validados como UUID antes de chegar ao banco.
- Container distroless, sem shell, rodando como usuário não-root.
- PII mínima: não são armazenados dados de cartão.

---

## Testes

```bash
go test ./...
# sem Go instalado:
docker run --rm -v "$PWD":/src -w /src golang:1.23-alpine go test ./...
```

Os testes unitários não precisam de banco nem de rede: usam o repositório em memória e adapters falsos, que implementam as mesmas portas. Cobrem:

- máquina de estados e validação de entrada;
- idempotência, incluindo **20 requisições simultâneas com a mesma chave → 1 cobrança**;
- falha do gateway (pagamento fica `FAILED`), mapeamento `503` vs `502`;
- sincronização com status desatualizado;
- webhook: aplicado, duplicado, fora de ordem, autenticação;
- cancelamento e estorno: transições inválidas recusadas sem chamar o gateway, e status mantido se o provedor falhar ou responder um status inesperado;
- adapter Juntos Se Faz contra um servidor HTTP simulado: contrato da requisição, rotas de cancel/refund, conversão de centavos, mapeamento de status, erros 401/422/429/503, resposta inválida, escape do id na URL e timeout;
- códigos HTTP 400, 401, 404, 422, 502, 503.

### Testes de integração (Postgres)

Rodam só quando `DATABASE_URL` está definida. Verificam a detecção de chave duplicada e que a transação do webhook faz rollback do evento quando a mudança de status falha. Com o Compose rodando:

```bash
docker compose up -d
set -a; . ./.env; set +a
docker run --rm --network apex-payments_default -v "$PWD":/src -w /src \
  -e DATABASE_URL="postgres://$POSTGRES_USER:$POSTGRES_PASSWORD@db:5432/$POSTGRES_DB?sslmode=disable" \
  golang:1.23-alpine go test ./internal/repository/postgres/
```

---

## Limitações conhecidas

- **O adapter Juntos Se Faz não foi validado contra a API real.** A ativação da conta de sandbox exigia um pagamento, o que não faz sentido para um ambiente de testes, então optei por não pagar. O adapter foi escrito a partir da [documentação pública](https://www.juntosefaz.com.br/gateway/docs) e testado contra um servidor HTTP que reproduz os contratos documentados (requisições, respostas e erros). Confirmei apenas que a API está no ar (responde `401 invalid_token` sem token). Para usar, basta preencher `JSF_TOKEN` e definir `PAYMENT_GATEWAY=juntosefaz`.
- **O staging do Juntos Se Faz não persiste nada**: `GET /payments/:id` sempre responde `pending`. Por isso o `sync` com o gateway real não muda o status; a mudança é demonstrada pelo webhook.
- **O provedor não envia webhooks reais** no staging (o recurso `webhooks` deles também é simulado). O endpoint `/webhooks/payments` usa um formato genérico (`event_id`, `external_id`, `status`) e pode ser testado pelo Swagger ou cURL.
- **O staging tem horário de funcionamento** (06:00–00:00). Fora dele, a API responde `503 GATEWAY_UNAVAILABLE`.
- **Falha no provedor marca o pagamento como `FAILED`**, inclusive em falhas temporárias. Repetir com a mesma `Idempotency-Key` devolve esse pagamento; para tentar de novo, o cliente usa uma chave nova. Uma evolução seria guardar falhas temporárias como "a reprocessar".
- Sem autenticação de clientes na API (fora do escopo mínimo; seria o próximo passo).

## Uso de Inteligência Artificial

Usei o **Claude Code** (Anthropic) como assistente durante todo o desenvolvimento:

| Etapa | Como a IA foi usada |
|---|---|
| Leitura do desafio | Resumo dos requisitos e dos critérios de avaliação |
| Stack e arquitetura | Comparação entre linguagens e entre arquitetura em camadas e hexagonal. A decisão final foi minha. |
| Projeto base | Análise de um projeto de integração com Asaas (TypeScript) de um colega, usado com autorização dele como referência de estados, idempotência e webhooks |
| Documentação do provedor | Leitura da referência da API Juntos Se Faz e levantamento do contrato e das limitações do staging |
| Código | Geração do esqueleto, do webhook, do adapter Juntos Se Faz e dos testes |
| Revisão | Revisão de código assistida que encontrou uma condição de corrida (cobrança duplicada com requisições simultâneas), um 500 com id malformado e validações faltando; todos corrigidos e cobertos por testes |
| Documentação | Rascunho deste README |

**Revisão e validação:** revisei o código gerado e validei com `go vet`, `gofmt`, testes automatizados (unitários e de integração com Postgres real) e testes manuais via cURL e Swagger UI contra a API rodando no Docker. Entendo e sei explicar as decisões técnicas do projeto.
