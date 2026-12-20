# Rui — backend em construção

## Contexto consolidado para o centralizador — 18/12/2026

- **Estado geral:** o backend Go e o frontend estão integrados para desenvolvimento local com dados fictícios. O servidor aceita somente loopback, exige configuração explícita e recusa produção. Contas, sessões e dados locais são voláteis; o projeto ainda não está pronto para produção.
- **Acesso local:** existem cadastro, login e saída fictícios em `/_dev/register`, `/_dev/login` e `/_dev/logout`, além do caminho técnico anterior `/_dev/session`. Há até 100 contas fictícias, com identidade, dados financeiros e chaves próprias. O cadastro cria uma sessão; o logout revoga apenas a sessão do dispositivo. Senhas de teste são derivadas e mantidas somente em memória. Cognito real não está integrado.
- **API financeira:** estão ligados ao servidor local planejamento, análise, lançamentos pontuais e recorrentes, edição e exclusão de série, exclusão e marcação de ocorrência, categorias e arquivamento, períodos e exportação JSON v1. A cópia de mês e a importação em lote foram removidas do escopo; não há migração dos dados existentes.
- **Integração do frontend:** o frontend em `../Front` usa a API local, obtém revisões, trata paginação e operações de resultado desconhecido, preserva formulários diante de conflitos e mantém consulta offline limitada à sessão. O repositório do frontend registra testes Chrome + Go aprovados; essa suíte não foi reexecutada nesta conferência do backend.
- **Sessão e sincronização:** no ambiente local, cada dispositivo tem sessão em memória com expiração após 20 minutos de inatividade; verificação automática não a renova. A API fornece a revisão financeira e uma rota explícita de atividade. O frontend implementa verificações a cada minuto enquanto visível e ao retornar. Sessão persistente e distribuída, vínculo ao Cognito e validação de concorrência entre instâncias permanecem pendentes.
- **Consistência e persistência:** o adaptador DynamoDB usa registros individuais, transações condicionais, revisão global e por recurso, época de restauração e chaves de idempotência. Revisões de escrita são protegidas e vinculadas à identidade e ao recurso. Em `409`, o cliente precisa revisar a edição; após `503 outcome_unknown` ou perda de resposta, repete a operação com método, recurso, corpo, revisão e chave originais. A exclusão de série deixa marcador e limpa filhos em lotes retomáveis.
- **Paginação e custos:** no DynamoDB, cada página HTTP ainda recompõe a partição financeira e compara revisão e época; não há snapshot histórico nem garantia de progresso sob escrita contínua. O limite estimado de 32 MiB para dados retidos não é teto de memória do processo. Os custos e latências reais não foram medidos; a alternativa de chaves ordenáveis e leitura das dependências está documentada nas decisões e depende de análise e testes antes de adoção.
- **Exclusão de conta:** há bloqueio da identidade, limpeza financeira retomável e interface para remoção da identidade. A coordenação durável com Cognito, backups e reconciliação após restauração permanece pendente. Não declarar exclusão completa enquanto houver dados a remover ou pendências de retenção.
- **Testes:** nesta conferência, `go test ./...` passou e o OpenAPI 3.1 passou na validação estrutural. O histórico registra seis testes de persistência e um teste HTTP aprovados no DynamoDB real das tabelas de teste, com dados fictícios removidos e `SYSTEM / RESTORE_EPOCH` preservado; AWS não foi consultada novamente nesta conferência. O detector `go test -race` continua pendente por falta de compilador C de 64 bits compatível. Os testes com autenticação simulada não validam Cognito ou sessão distribuída.
- **Próximas dependências:** implementar e validar Cognito, autorização e sessões distribuídas; provisionamento e permissões com o executor de infraestrutura; proteção e rotação dos segredos de revisão; retenção dos registros idempotentes e do histórico de regras; limpeza autônoma de filhos; exclusão coordenada e política de backups; medições de capacidade; e integração final do frontend com os serviços reais. Não houve provisionamento, publicação, commit ou push nesta conferência.

A configuração de execução, as rotas e os testes estão detalhados nas seções seguintes; os protocolos e limitações técnicas estão em [docs/decisoes-iniciais.md](docs/decisoes-iniciais.md) e o contrato em [docs/openapi.yaml](docs/openapi.yaml).

## Jornada de acesso local

O servidor de desenvolvimento aceita cadastro fictício em `POST /_dev/register` com nome, e-mail e senha (8 a 256 bytes), login em `POST /_dev/login` com e-mail e senha, e saída em `POST /_dev/logout` com os cabeçalhos da sessão. Cadastrar também inicia a sessão. Os e-mails são normalizados, duplicatas retornam 409 e credenciais incorretas retornam 401. As senhas de teste são derivadas com PBKDF2 e salt aleatório em memória. Cada uma das até 100 contas tem identidade, armazenamento financeiro e chaves de revisão próprios. Logout revoga somente a sessão do dispositivo, e 20 minutos de inatividade continuam encerrando a sessão.

As respostas de acesso retornam `bearer`, `deviceSession`, `name` e `email`. O cliente mantém os dois segredos exclusivamente em memória. A configuração original de loopback, opt-in e CORS permanece exigida. O fluxo anterior `/_dev/session` continua disponível para os testes de desenvolvimento. Todo o cadastro e seus dados desaparecem ao reiniciar o processo Go. A implementação é exclusiva para testes fictícios, sem integração com Cognito ou persistência distribuída.

Validação registrada anteriormente com `go test ./...` e a suíte Chrome + Go de `../Front/tests/browser.py`: passaram cadastro, login, duplicidade, senha inválida, isolamento de dados, revogação por dispositivo, reinício simulado do servidor e fluxos financeiros. Nesta conferência, `go test ./...` e a validação estrutural OpenAPI passaram; a suíte de navegador não foi reexecutada.

O Rui é um aplicativo de planejamento financeiro pessoal. O backend está na primeira etapa de desenvolvimento e usa o diretório `../Front` como referência oficial das regras existentes.

**Estado atual:** o servidor de desenvolvimento local oferece os handlers financeiros de leitura e escrita com contas fictícias isoladas e armazenamento em memória. Cognito real, sessão distribuída e exclusão completa de conta continuam pendentes. O servidor local é exclusivo de desenvolvimento.

## Integração local com o frontend

O executável atende somente em um endereço IP de loopback e exige `RUI_MODE=development`, `RUI_ALLOW_INSECURE_DEV_AUTH=INSECURE_SYNTHETIC_ONLY` e um segredo fictício `RUI_DEV_BEARER` de pelo menos 32 bytes. A configuração de produção é recusada. Todas as contas, sessões, dados financeiros, chaves e resultados de idempotência locais são perdidos ao reiniciar. Cada dispositivo tem uma sessão independente. O endpoint legado de teste usa uma identidade fictícia padrão.

Para o frontend do Rui, configure `RUI_DEV_CORS_ORIGIN` com **uma única origem local exata**, `http://127.0.0.1:4173`. Sem essa variável, CORS fica desabilitado. Origens externas e curingas são recusados. A origem precisa corresponder exatamente à usada pelo navegador, inclusive host e porta. A aplicação usa a API em `http://127.0.0.1:8080`.

O frontend usa `POST /_dev/register` ou `POST /_dev/login` com dados fictícios e recebe `bearer` e `deviceSession`; `POST /_dev/logout` revoga a sessão do dispositivo. Há também o fluxo técnico anterior `POST /_dev/session`, com `Authorization: Bearer <segredo-fictício>`, que retorna `deviceSession` para a identidade fictícia padrão. Em ambos os casos, envie o bearer e `X-Device-Session` nas chamadas `/api/v1`. Mantenha os segredos somente em memória, fora do código e dos logs. Os fluxos são exclusivos do servidor fictício; Cognito continua pendente.

As rotas e os esquemas completos estão em [docs/openapi.yaml](docs/openapi.yaml):

| Operação | Rotas principais |
| --- | --- |
| Planejamento e análise | `GET /api/v1/planning/{month}` e `GET /api/v1/analysis/expenses?from=YYYY-MM&to=YYYY-MM` |
| Lançamentos | `GET` e `POST /api/v1/entries`; `GET`, `PUT` e `DELETE /api/v1/entries/{id}` |
| Ocorrências | `GET` e `DELETE /api/v1/entries/{id}/occurrences/{month}`; `PUT` e `DELETE /api/v1/entries/{id}/status/{month}` para marcar e desmarcar |
| Categorias | `GET` e `POST /api/v1/categories`; `GET`, `PUT` e `DELETE /api/v1/categories/{id}`, sendo `DELETE` um arquivamento |
| Períodos | `GET`, `PUT` e `DELETE /api/v1/periods/{month}`, sendo `DELETE` a restauração do período padrão |
| Sincronização e exportação | `GET /api/v1/sync/revision`, `POST /api/v1/session/activity` e `GET /api/v1/export` |

Para criar lançamento ou categoria, obtenha `{ "revision": "..." }` em `GET /api/v1/write-context`. Para editar ou excluir, obtenha a revisão no `GET` do recurso; para marcar ou excluir uma ocorrência, use o `GET` de sua ocorrência. Envie `X-Expected-Revision` com essa revisão e `Idempotency-Key` com um identificador único da operação. O resultado de criação ou edição de lançamento tem formato `{ "revision": "...", "entry": { ... } }`; para categoria, `{ "revision": "...", "category": { ... } }`. O `GET` individual do lançamento retorna a série sem marcas e exceções; use a listagem para consultar `markedMonths` e `excludedMonths`. O `GET` da ocorrência retorna somente sua revisão.

Os corpos de escrita usam `Content-Type: application/json`. Um lançamento fictício pode ser `{"name":"Aluguel","kind":"expense","amount":150000,"frequency":"monthly","start":"2026-01","categoryId":"..."}`; `amount` é inteiro em centavos e `end` é opcional. Uma categoria pode ser `{"name":"Casa","kind":"expense","icon":"house","color":"#5489b8"}`; cores e ícones válidos constam no contrato e no domínio. Períodos usam `{"from":"2026-12-01","to":"2026-12-31"}`.

Listagens retornam `{ "revision": "...", "items": [...], "nextCursor": "..." }`; `nextCursor` é `null` na última página. Use o mesmo limite e filtros ao continuar. Em `409`, descarte todas as páginas obtidas e reinicie; um cursor inválido, expirado ou de outro usuário retorna `400`. Erros seguem `{ "code": "...", "message": "..." }`. Em `409` numa edição, preserve os dados digitados e peça revisão ao usuário. Em `503 outcome_unknown` ou perda de resposta, repita **o mesmo método, recurso, corpo, revisão original e chave**, sem gerar outra chave. A exclusão de série no adaptador DynamoDB pode precisar de repetições para terminar a limpeza; no servidor local, os filhos são removidos em memória.

Enquanto o aplicativo estiver ativo, verifique `GET /api/v1/sync/revision` a cada minuto e ao retornar ao primeiro plano. A verificação não renova a sessão. Se a revisão mudar, busque uma visão completa; preserve formulários abertos e não reenvie edições automaticamente. Apenas cliques, digitação e interações equivalentes devem provocar `POST /api/v1/session/activity`. A sessão de cada dispositivo expira aos **20 minutos de inatividade**, inclusive com verificações automáticas. Após `401`, inicie uma nova sessão fictícia. Edições são somente online.

Os testes locais incluem fluxos HTTP de categorias, lançamentos pontuais e recorrentes, marcas, invalidação após edição de série, períodos, exportação, paginação, conflitos concorrentes, sincronização, CORS e expiração controlada da sessão. `go test ./...`, `go vet ./...` e a validação estrutural OpenAPI passaram; o detector de corrida permanece pendente por falta de compilador C de 64 bits compatível. Nesta etapa, os seis testes de persistência e o teste HTTP integrado ao DynamoDB real também passaram nas tabelas de teste autorizadas: cada caso conferiu a conta, região e tabelas, removeu os dados fictícios e verificou o registro completo `SYSTEM / RESTORE_EPOCH`. A autenticação desses testes é simulada; eles não validam Cognito ou sessão distribuída.

## Atualização — escritas HTTP e paginação

- Foram implementados handlers para criar, consultar, editar e excluir lançamentos; obter revisão, marcar, desmarcar e excluir ocorrências; e criar, consultar, editar e arquivar categorias. São construídos por `api.NewHandlerWithCommands`, com adaptador DynamoDB nos testes de integração e armazenamento fictício no servidor local.
- Antes de criar, o cliente obtém uma revisão em `GET /api/v1/write-context`. Antes de editar ou excluir, obtém a revisão no `GET` do recurso ou da ocorrência. Cada escrita exige `X-Expected-Revision` e `Idempotency-Key`. A revisão preserva a versão anterior criptografada e é vinculada à identidade e ao recurso, permitindo repetir a mesma operação após resultado desconhecido, sem expor seus dados no cabeçalho. Identificadores de criação são estáveis para a identidade e a chave de operação. A mesma chave não pode ser usada para outra operação.
- Exclusão de série grava um marcador e limpa filhos em lotes; cada requisição executa até dez lotes de 90 registros. Se a limpeza não terminar ou sua resposta for desconhecida, retorna `503` e o cliente deve repetir a mesma requisição com revisão e chave originais. `204` confirma limpeza dos filhos, mantendo o marcador. Operações idempotentes e regras ainda não têm política de retenção validada.
- Paginação: nenhuma otimização foi aplicada às listagens porque elas ordenam por identificador e dependem de regras e ocorrências armazenadas separadamente, enquanto as chaves DynamoDB são hashes. Com o adaptador DynamoDB, para cada uma das `P` páginas HTTP, o código relê toda a partição: duas leituras transacionais de metadados e `Q` consultas paginadas, além da materialização e ordenação em memória. Assim, o trabalho cresce aproximadamente com `P × (2 leituras transacionais + Q consultas)`; isto descreve a implementação, não é medição de custo, latência ou capacidade. O servidor local recompõe seus dados em memória e não faz consultas AWS. O limite estimado de 32 MiB do snapshot DynamoDB não é teto de memória do processo. Mudanças concorrentes invalidam a leitura e podem impedir progresso.
- Alternativa a avaliar com infraestrutura: organizar itens por chave ordenável de identificador, paginar registros de interesse e buscar suas regras e ocorrências, conferindo a revisão global antes e depois de cada página. Isso exige definir layout, migração, custo de leituras adicionais, consistência e testes de concorrência antes da adoção; um filtro DynamoDB isolado não elimina a leitura dos itens filtrados. Não há medições reais nesta etapa.
- Testes com dados fictícios passaram no DynamoDB real para criação e edição de categoria e série, repetição idempotente e rejeição de chave reutilizada com outro corpo, escritas concorrentes na mesma ocorrência, marcação/desmarcação, invalidação de marcação após encurtar e estender série, exclusão de ocorrência, arquivamento, rejeição de nova associação a categoria arquivada e exclusão de série. A execução conferiu conta `371181325913`, região `us-east-1` e tabelas autorizadas, limpou a partição fictícia e preservou `SYSTEM / RESTORE_EPOCH`. Autenticação no teste é simulada.
- Permanecem pendentes autenticação Cognito e sessões distribuídas reais, a execução do detector de corrida em compilador compatível, medição de carga e custos, gestão e rotação das chaves, retenção e recuperação, além da adaptação do frontend ao novo contrato. Não foram alterados frontend ou infraestrutura.

## Continuação — backend independente de infraestrutura

- **Implementado:** `GET /api/v1/sync/revision` consulta fortemente apenas os metadados e a época da conta, sem recompor toda a partição financeira nem registrar atividade. Sua revisão é igual à das leituras financeiras e muda quando uma transação financeira modifica a conta. As demais listagens continuam recompondo a partição a cada página.
- **Segurança simulada:** `internal/auth` exige interfaces de verificação de identidade, sessão e verificação de conta ativa. `internal/session` oferece implementação em memória por dispositivo: verificação não renova, somente atividade explícita renova, e expiradas ou revogadas não são reativadas. O relógio é consultado sob o bloqueio do processo. Essa solução não coordena instâncias nem sobrevive a reinicialização; verificador Cognito e sessão distribuída permanecem pendentes.
- **Exclusão:** `internal/service/deletion.go` coordena o bloqueio, a limpeza financeira em lotes e uma interface idempotente para remover a identidade. Testes usam provedor simulado. A tarefa durável, o provedor Cognito, a retenção de backups e a reconciliação após restauração continuam pendentes; a exclusão completa nunca é declarada por esse componente.
- **Rotação:** serviços aceitam uma chave de assinatura atual e até quatro anteriores apenas para verificar cursores e revisões de período. Manter chaves antigas até resolver operações de resultado desconhecido e expirar os cursores; a gestão segura e distribuição para todas as instâncias dependem de infraestrutura. O servidor local gera chave efêmera e perde dados ao reiniciar.
- **Servidor:** `cmd/rui` aceita somente desenvolvimento com opt-in explícito, endereço IP de loopback e segredo de teste. Usa identidade e dados fictícios em memória, sem AWS, e conecta os handlers de leitura e escrita. Recusa iniciar em modo de produção.
- **Testes:** os testes locais cobrem sessão e revogação concorrente, autenticador simulado, isolamento, sincronização, rotação, exclusão retomável e o servidor em processo. O executável foi iniciado em loopback e respondeu a uma consulta usando sessão fictícia. O teste de sincronização com a persistência real passou nas tabelas AWS autorizadas, após verificar conta, região e tabelas; a partição fictícia foi removida e o registro `SYSTEM / RESTORE_EPOCH` foi preservado. O teste usa autenticador simulado e não valida Cognito nem sessão distribuída.
- **Limitação de teste:** `go test -race` foi tentado, mas o compilador MinGW disponível não suporta modo de 64 bits; o detector de corrida precisa ser executado em ambiente com compilador compatível. Os testes concorrentes normais passaram. `go test ./...` pode retornar erro na limpeza de executáveis temporários bloqueados pelo Windows após executar os pacotes; nesse caso, execute os binários compilados diretamente como descrito abaixo.

### Executar o servidor de desenvolvimento

Com Go 1.26, na raiz do backend, configure um segredo temporário fictício na memória do processo e inicie o servidor:

```powershell
$env:RUI_MODE = 'development'
$env:RUI_LISTEN = '127.0.0.1:8080'
$env:RUI_ALLOW_INSECURE_DEV_AUTH = 'INSECURE_SYNTHETIC_ONLY'
$env:RUI_DEV_CORS_ORIGIN = 'http://127.0.0.1:4173'
$random = New-Object byte[] 32
$generator = [System.Security.Cryptography.RandomNumberGenerator]::Create()
$generator.GetBytes($random)
$generator.Dispose()
$env:RUI_DEV_BEARER = [Convert]::ToBase64String($random)
go run ./cmd/rui
```

Em outro processo que receba o mesmo segredo por um meio seguro, envie `POST /_dev/session` com `Authorization: Bearer <segredo>`; use o campo `deviceSession` da resposta no cabeçalho `X-Device-Session` das rotas `/api/v1`, junto ao mesmo bearer. Não imprima nem registre esses valores. A sessão é encerrada ao reiniciar o processo e expira após 20 minutos sem `POST /api/v1/session/activity`. Apenas interações reais devem chamar essa rota; `GET /api/v1/sync/revision` não renova a sessão. O endpoint `/_dev/session` não pertence à API de produção.

Para experimentar em uma única sessão PowerShell, depois de definir as variáveis acima, execute os comandos seguintes **em vez de `go run`**. Os valores sensíveis permanecem em variáveis do processo; não os imprima nem os envie ao executor do frontend.

```powershell
New-Item -ItemType Directory -Force .cache | Out-Null
go build -o .cache/rui-dev.exe ./cmd/rui
$ruiServer = Start-Process -FilePath .\.cache\rui-dev.exe -PassThru -WindowStyle Hidden
$ruiHeaders = @{ Authorization = 'Bearer ' + $env:RUI_DEV_BEARER }
$ruiSession = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:8080/_dev/session' -Headers $ruiHeaders
$ruiHeaders['X-Device-Session'] = $ruiSession.deviceSession
$ruiContext = Invoke-RestMethod -Uri 'http://127.0.0.1:8080/api/v1/write-context' -Headers $ruiHeaders
$ruiHeaders['X-Expected-Revision'] = $ruiContext.revision
$ruiHeaders['Idempotency-Key'] = [guid]::NewGuid().ToString()
$ruiBody = @{ name='Renda fictícia'; kind='income'; amount=10000; frequency='once'; start='2026-12' } | ConvertTo-Json -Compress
$ruiCreated = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:8080/api/v1/entries' -Headers $ruiHeaders -ContentType 'application/json' -Body $ruiBody
Stop-Process -Id $ruiServer.Id
```

O servidor precisa estar pronto antes da primeira chamada; se necessário, repita a chamada de sessão. No frontend, configure a origem CORS correspondente e obtenha o segredo fictício por uma entrada local protegida ou outro canal apropriado de desenvolvimento, mantendo-o somente em memória.

O servidor local oferece leitura e escrita dos recursos financeiros, sincronização e exportação. Ele começa com categorias padrão e sem lançamentos. Não há persistência após reinício nem integração com Cognito. O servidor não deve ser disponibilizado fora da máquina.

Para manter o ambiente de teste limitado, o armazenamento local aceita até 10.000 operações idempotentes, 10.000 registros de lançamentos, 5.000 categorias e 100.000 ocorrências por execução; os valores incluem registros mantidos em memória. Ao atingir um limite, a operação falha e é necessário reiniciar o ambiente ou usar menos dados fictícios. Esses limites locais não substituem testes de capacidade do DynamoDB.

## Atualização para o centralizador — 18/12/2026

- **Feito nesta etapa:** separação de identidade confiável, serviços financeiros, adaptador DynamoDB e camada HTTP; handlers `GET` de planejamento mensal, lançamentos, categorias, análise de gastos e exportação JSON v1, além de `GET`, `PUT` e `DELETE` de períodos. São testados em processo com autenticação simulada. O domínio mantém cálculo de totais e blocos; o relatório inclui categorias arquivadas. A autenticação real continua pendente; há listener apenas no servidor de desenvolvimento local.
- **Concorrência e leitura:** as gravações existentes usam condições, revisões por recurso, revisão global e chaves de idempotência. A leitura recompõe os dados e confere revisão e época de restauração antes e depois. As listas usam cursor assinado vinculado à identidade, filtros, limite e revisão, com validade de cinco minutos; se houver alteração, retornam conflito e o cliente deve reiniciar a leitura completa.
- **Custo e limite atuais:** cada página HTTP recompõe novamente toda a partição financeira, inclusive histórico e registros de idempotência; isso pode gerar muitas leituras e falhar ao ultrapassar limites de páginas ou itens. Há também orçamento estimado de 32 MiB para dados retidos do snapshot, que não é limite rígido de memória do processo: a página já foi decodificada e a exportação usa memória adicional. Não há fotografia histórica nem garantia de progresso durante escritas contínuas. O crescimento e a compactação segura do histórico e a retenção dos registros de idempotência permanecem pendentes.
- **Contrato:** `docs/openapi.yaml` é um contrato OpenAPI 3.1 em evolução; os handlers financeiros de leitura e escrita são injetáveis, e a exclusão de conta não está implementada em HTTP. As rotas de revisão e atividade existem para o servidor local; a sessão de produção continua pendente. Escritas usam revisão e `Idempotency-Key`; `503 outcome_unknown` exige repetir método, recurso, corpo, revisão original e chave.
- **Segurança e requisitos externos:** faltam Cognito, autorização e sessão distribuídas, coordenação de exclusão real com Cognito e backups, e protocolo de restauração. O frontend deverá implementar verificações de atualização, preservar formulários, revisar conflitos e impedir edição offline. Infraestrutura deverá definir identidade restrita para testes e distribuir com segurança as chaves de assinatura atuais e anteriores, além de retenção e restauração.
- **Situação dos testes:** testes locais dos pacotes e `go vet` passaram. A suíte financeira com seis casos foi executada anteriormente nas tabelas AWS de teste; a integração dos novos handlers com DynamoDB está descrita na seção de verificações abaixo. Os testes com autenticador simulado não validam segurança, Cognito ou sessão.

## O que já foi feito

### Inspeção e decisões iniciais

- Foram inspecionados o README, os módulos de domínio e persistência e os testes do frontend. A fórmula preservada é: **disponível para viver = entradas − gastos fixos**. O usuário não precisa registrar gastos cotidianos individualmente.
- Foram registradas as regras observadas, a proposta revisada de persistência, os pontos de integração e as decisões pendentes em [docs/decisoes-iniciais.md](docs/decisoes-iniciais.md).
- Foi criado e validado um [rascunho OpenAPI](docs/openapi.yaml) com rotas financeiras, exemplos, erros e propostas de revisão e paginação. Os handlers de leitura existem para integração em processo; não há endpoints publicados.
- Por decisão de produto de 17/12/2026, a cópia de mês saiu do escopo. Foram retiradas do backend as rotas propostas, a função em memória e seu teste específico. A antiga proposta de gerações completas, concessões e ativação foi descartada; o frontend será ajustado posteriormente e não foi alterado nesta etapa.
- Foram aprovados a sincronização por minuto e ao retornar, sem renovar a sessão; sessão individual por dispositivo com expiração após 20 minutos de inatividade; preservação dos formulários e conflitos; e exportação compatível com JSON v1. São requisitos aprovados, não funcionalidades já disponibilizadas.

### Código de domínio

O pacote `internal/domain` é independente de HTTP e AWS e trabalha com dados em memória:

- Validação de meses `YYYY-MM`, datas civis e períodos inclusivos de até 366 dias; cálculo do período padrão do mês.
- Totais de entradas, gastos e saldo em centavos inteiros, com detecção de estouro em operações de soma.
- Divisão do saldo em blocos consecutivos de até sete dias, incluindo o último bloco menor, com distribuição dos centavos residuais a partir do primeiro bloco, inclusive em déficits.
- Lançamentos pontuais e mensais, recorrência com fim opcional, exclusão de ocorrência mensal e marcações mensais que não alteram os totais.
- Edição de série preservando exceções e as marcações que continuam aplicáveis.
- Categorias padrão e reservadas, validação de categoria e ícone, edição e arquivamento. A lista `internal/domain/icons.txt` foi extraída do frontend oficial.
- Cálculo de gastos por identificador de categoria em intervalo inclusivo, considerando recorrências e exceções.
- Avaliação de marcação contra histórico de regras de série, com rejeição de histórico ausente ou incompleto.
- Sessão em memória que distingue verificação de interação e aplica o limite de 20 minutos com concorrência dentro do processo. Não persiste sessões nem coordena servidores.

### Persistência parcial e exportação

- `internal/persistence/dynamo` usa o SDK oficial para inicializar dados financeiros e categorias padrão e para períodos, categorias, lançamentos, ocorrências e regras de série. As alterações usam transações condicionais, revisão por item, revisão global, época de restauração e idempotência. Categorias arquivadas permanecem no histórico; a exclusão de série deixa um marcador que impede reutilizar o ID, e a limpeza dos itens filhos pode ser retomada em lotes. Inicializar dados financeiros não cria identidade no Cognito nem sessão.
- A leitura interna percorre páginas e verifica revisão e época antes e depois; não retorna resultados parciais quando detecta mudança ou excede limites. `internal/persistence/dynamo/export.go` monta a exportação v1 a partir da leitura completa, e `internal/exportv1` valida e serializa o JSON. O handler de exportação existe, mas ainda falta integração com servidor seguro e verificação com o frontend executando.
- A persistência recebe uma identidade que deve vir de autenticação confiável e **não valida sessão**. Não expor essas funções sem as camadas de autenticação e autorização.
- A exclusão de conta tem uma primeira etapa: bloqueio transacional da identidade e do planejamento e limpeza financeira retomável em lotes. Ela mantém um marcador de exclusão e **não declara a conta excluída por completo**; a exclusão no Cognito e as pendências de backups continuam em aberto.

Essas funções são uma base, não uma implementação completa de todas as regras ou integrações. O relatório desempata pelo nome com ordenação de português brasileiro; a equivalência com versões específicas do navegador ainda precisa de testes.

## O que falta

### Contrato e API

- Concluir o contrato OpenAPI de escrita, revisões por recurso, idempotência e resultados desconhecidos e alinhá-lo aos pontos de integração do frontend. O rascunho atual já passou na validação estrutural OpenAPI.
- Justificar e detalhar as operações adicionais necessárias para sessão e exclusão de conta antes de consolidar as rotas.
- Implementar o servidor REST seguro com prefixo `/api/v1` e as demais rotas do contrato. O servidor local já conecta os handlers financeiros e padroniza validações e erros sem expor detalhes internos.
- Ampliar testes de domínio e de ponta a ponta das operações de lançamentos, categorias e ocorrências; os handlers usam as regras e transações existentes.
- Integrar e testar a exportação aprovada como compatível com JSON v1 do frontend. Não há requisito de importação em lote ou migração dos dados existentes.

### Persistência e concorrência

- Concluir e revisar a [persistência por registros individuais](docs/decisoes-iniciais.md), especialmente sua integração ao cadastro Cognito, a composição das leituras para a API e o tratamento de falhas e manutenção. Revisar com infraestrutura os pontos de identidade, restauração e isolamento.
- Ampliar a validação de transações e concorrência para edição de série, exclusão e marcação de ocorrência, arquivamento de categoria e demais alterações. O [documento de decisões](docs/decisoes-iniciais.md) compara alternativas para o histórico de regras e apresenta estimativas hipotéticas; sua compactação e os custos reais continuam pendentes.
- Verificar a comparação de nomes de categoria contra vetores do navegador: o domínio usa minúsculas Unicode para português brasileiro, em vez de `strings.EqualFold`, mas versões diferentes de Unicode entre Go e navegador ainda podem divergir.
- Aperfeiçoar a leitura paginada consistente, recuperação de falhas e limpeza de itens filhos. A implementação atual detecta mudanças por revisão global, assina cursores e oferece limpeza retomável, mas não oferece fotografia histórica e pode precisar de novas tentativas.
- Integrar e testar a sincronização entre dispositivos no frontend e com sessões reais: a rota de revisão está implementada, mas o agendamento a cada minuto, a preservação de formulários e a apresentação de conflitos ainda dependem do frontend.
- Implementar isolamento por usuário autenticado e o processo retomável de exclusão de conta após a validação da proposta, incluindo coordenação com Cognito e restauração de backups.

### Autenticação, sessão e exclusão de conta

- Integrar o Amazon Cognito e validar no backend assinatura, emissor, validade, tipo de token e cliente autorizado. Obter a identidade dos dados verificados, sem confiar em identificadores de usuário enviados pelo frontend. Não criar armazenamento próprio de senhas.
- Implementar criação, vínculo, renovação e revogação de sessão distribuída por dispositivo para expirar após **20 minutos de inatividade**. A validação do JWT por si só não cumpre esse requisito. Antes de expor a API, resolver e testar o risco de uma atualização atrasada reativar sessão já expirada ou revogada; a implementação local em memória não resolve concorrência entre instâncias.
- Concluir a exclusão coordenada da identidade Cognito e dos dados financeiros, com repetição segura após falhas. O bloqueio e a limpeza financeira em lotes existem, mas ainda precisam de um orquestrador e de integração Cognito. Definir com infraestrutura a retenção e remoção dos backups e a durabilidade do marcador de exclusão após restauração. Não declarar a exclusão completa enquanto houver dados ou pendências de retenção.
- Garantir criptografia em trânsito e em repouso com infraestrutura AWS e KMS, e evitar dados financeiros, senhas e tokens nos logs.

### Frontend, infraestrutura e entrega

- Integrar o frontend à API e ao Cognito, tratar gravações assíncronas e conflitos e permitir apenas consulta offline, sem login ou edição offline. O frontend atual ainda usa armazenamento local e tem telas de login em prévia.
- Alinhar com o executor de infraestrutura Cognito, DynamoDB, permissões, criptografia, backups e recuperação. Terraform e provisionamento pertencem ao executor de infraestrutura.
- Evoluir o servidor local fictício para integração futura com Cognito e armazenamento de sessão seguro. Definir CI/CD e deploy com o projeto.
- Não há repositório Git inicializado nesta pasta no estado inspecionado; versionamento e integração com GitHub ainda precisam ser configurados conforme as decisões do projeto.

### Testes pendentes

- Complementar a cobertura de domínio e verificar a correspondência com os testes e comportamentos do frontend, inclusive ordenação, validações e casos de borda.
- Expandir os testes dos handlers de leitura e escrita, validações, erros e integração da exportação com o frontend.
- Testar autenticação, autorização, isolamento entre usuários, expiração e concorrência de sessão.
- Ampliar os testes de integração com DynamoDB para falhas, recuperação, limpeza e concorrência. Foram testados períodos, categorias, série, ocorrência, paginação com alteração, exportação, limpeza e isolamento entre identidades fictícias; exclusão de conta, autenticação e os demais cenários ainda estão pendentes.
- Testar a integração com Cognito, exclusão de conta e o fluxo com o frontend quando os componentes estiverem disponíveis.

## Verificações realizadas

- **Executado anteriormente:** seis testes Go de domínio passaram com dados fictícios. Um deles era exclusivo da cópia de mês e foi removido junto com a funcionalidade.
- **Executado após a mudança de escopo:** os cinco testes de domínio restantes passaram com dados fictícios; o teste de edição de série também verifica que uma marcação invalidada não retorna ao ampliar o período. O binário compilado foi executado diretamente.
- **Executado após a mudança de escopo:** `go vet ./...` passou.
- **Executado em 18/12/2026:** 25 testes locais de domínio, sessão em memória, exportação e persistência com simulador passaram, incluindo conflitos, idempotência, retomada de limpeza, conta bloqueada e alteração durante paginação. `go vet ./...` também passou.
- **Executado nesta continuação:** `go test ./...` e `go vet ./...` passaram. Os novos testes cobrem serviços, erros HTTP, isolamento de cursores e revisões por identidade e mês, validação de período e resposta para resultado desconhecido. Também foram executados diretamente os binários de serviço, API e adaptador.
- **Informado pelo proprietário:** `TestIntegrationPeriod` passou no DynamoDB real, em `us-east-1`, nas tabelas `rui-test-data` e `rui-test-identity`; os registros fictícios foram removidos. Essa execução não foi observada diretamente nesta sessão.
- **Executado em 18/12/2026:** os seis testes de integração passaram em uma execução completa nas tabelas AWS de teste. Cobrem inicialização financeira com categorias padrão, períodos, categorias, lançamentos, ocorrências, histórico, exportação v1, alteração durante paginação, limpeza em lotes, bloqueio e limpeza financeira de conta fictícia e isolamento entre duas identidades. Antes de cada teste, a execução conferiu conta `371181325913`, região `us-east-1`, nomes, ARNs e chaves das tabelas. Após cada teste, verificou que as partições fictícias estavam vazias e que o atributo `epoch` de `SYSTEM / RESTORE_EPOCH` permaneceu igual. Uma verificação posterior comparou o registro completo antes e depois de um teste de período; a suíte foi atualizada para repetir essa comparação em cada caso. Esses testes não validam Cognito, backups ou sessão autenticada.
- **Executado em 18/12/2026:** `TestIntegrationReadHandlers` passou nas mesmas tabelas AWS. Exercitou HTTP em processo com autenticador fictício, serviço, adaptador real e DynamoDB: planejamento, paginação invalidada por alteração, exportação v1 com marcação, análise de gastos e leitura, gravação e restauração de período, incluindo repetição idempotente e conflito de revisão. Conferiu conta, região, tabelas e chaves antes de gravar; removeu a partição fictícia, confirmou que ficou vazia e comparou o registro completo `SYSTEM / RESTORE_EPOCH` antes e depois. Não valida autenticação nem sessão.
- **Executado em 18/12/2026:** validação estrutural do OpenAPI 3.1 com `openapi-spec-validator`, sem erros. Isso não equivale à validação de segurança ou à implementação de todas as rotas descritas.
- **Limitação observada:** `go test ./...` executou os testes, mas o comando retornou erro porque o Windows impediu a remoção imediata do executável temporário. A alternativa abaixo executou os testes com sucesso.
- **Não executado:** testes de frontend, pois `node` não estava disponível no `PATH`, nem testes com Cognito ou dados reais. A conexão inicial à AWS exigiu usar os certificados confiáveis do Windows e o perfil `rui`; os testes posteriores usaram apenas registros fictícios.

## Executar os testes de domínio

Com Go 1.26, na raiz do projeto:

```powershell
go test ./...
```

Se o Windows impedir a remoção imediata do executável temporário, compile e execute o teste separadamente:

```powershell
New-Item -ItemType Directory -Force .cache | Out-Null
go test -c -o .cache/domain.test.exe ./internal/domain
.\.cache\domain.test.exe '-test.v'
go test -c -o .cache/export.test.exe ./internal/exportv1
.\.cache\export.test.exe '-test.v'
go test -c -o .cache/session.test.exe ./internal/session
.\.cache\session.test.exe '-test.v'
go test -c -o .cache/dynamo.test.exe ./internal/persistence/dynamo
.\.cache\dynamo.test.exe '-test.v'
```

## Teste de integração opcional

Os testes `TestIntegrationPeriod`, `TestIntegrationCategory`, `TestIntegrationEntryOccurrence`, `TestIntegrationIsolationAndConcurrentOccurrence`, `TestIntegrationInitializeAccount` e `TestIntegrationFinancialAccountDeletion` estão protegidos pela tag `integration` e ficam desativados por padrão. Eles gravam e apagam apenas itens fictícios em tabelas existentes; não criam tabelas. Antes de cada teste, o código confirma a conta `371181325913`, a região e as duas tabelas autorizadas. Configure no processo:

- `RUI_TEST_CONFIRM=ISOLATED_TABLES_ONLY`, `RUI_TEST_DATA_TABLE`, `RUI_TEST_IDENTITY_TABLE` e `RUI_TEST_AWS_REGION`.
- Perfil AWS `rui` autenticado na conta informada, com credenciais carregadas pelo provedor do SDK; não coloque chaves ou token em comandos, arquivos versionados ou logs. Se o ambiente exigir um conjunto de certificados confiáveis, configure `AWS_CA_BUNDLE` com o caminho apropriado.
- As tabelas devem ser exatamente `rui-test-data` e `rui-test-identity`, em `us-east-1`, com chaves de texto `pk` e `sk`. A tabela de identidade precisa conter previamente `pk=SYSTEM`, `sk=RESTORE_EPOCH` e um atributo de texto `epoch` não vazio. Endpoints personalizados e DynamoDB Local não são usados por essa suíte.

```powershell
go test -tags=integration -run TestIntegration -v ./internal/persistence/dynamo
go test -tags=integration -run TestIntegrationReadHandlers -v ./internal/adapter/dynamoreader
```

Cada teste tenta remover os itens fictícios que criou, verifica se suas partições estão vazias e relê a época de restauração sem modificá-la. Falha de rede ou interrupção pode deixar itens órfãos; a execução informa a partição sintética para permitir sua limpeza no ambiente de teste. A suíte não substitui os testes pendentes de autenticação, exclusão de conta e integração completa.

A pasta `.cache/` é ignorada pelo Git. Não foram provisionados recursos AWS, nem realizados publicação, commits ou pushes.
## Atualização de integração de produção (20/12/2026)

Foram adicionados verificador JWT Cognito (`internal/auth/cognito.go`), sessões por dispositivo no DynamoDB (`internal/persistence/dynamo/session.go`), leitura forte do estado da conta, composição configurável (`internal/runtime/runtime.go`) e entrada API Gateway/Lambda (`cmd/rui-lambda`, `internal/lambdahttp`). O `cmd/rui` permanece fictício, em loopback, e não deve ser usado como produção.

Para executar a composição Lambda, o Terraform deverá fornecer `RUI_DATA_TABLE`, `RUI_IDENTITY_TABLE`, `RUI_COGNITO_ISSUER`, `RUI_COGNITO_CLIENT_ID` e `RUI_CURSOR_KEY_SECRET_ARN`. O segredo é carregado do Secrets Manager e pode conter a chave atual e anteriores para rotação. A região vem da configuração padrão do SDK. Nenhuma dessas variáveis deve conter credenciais ou ser registrada em logs.

Permissões mínimas da role da API: `dynamodb:GetItem`, `Query`, `TransactGetItems`, `TransactWriteItems`, `PutItem` e `UpdateItem`, restritas às duas tabelas e às ações efetivamente usadas; `kms:Decrypt` somente se a configuração/segredo for cifrado por KMS. A role não precisa de permissões Cognito para validar JWT via JWKS. API Gateway precisa apenas invocar a Lambda; CloudWatch Logs deve ter retenção definida e filtros para não registrar tokens ou dados financeiros.

Limitações conhecidas: a sessão DynamoDB usa condição `expiresAt > agora` calculada pelo processo; sem relógio/atraso limitados não há prova de rejeição no instante exato de 20 minutos. TTL é somente limpeza. Operações já autorizadas continuam podendo terminar após logout/expiração, conforme decisão aprovada. Exclusão Cognito, backups/restauração, rotação operacional de segredos e Terraform ainda pertencem à infraestrutura e não foram provisionados.

Verificação local desta etapa: `go test ./...` passou. Não foram executadas chamadas AWS nem recursos provisionados.

### Atualização de infraestrutura — 20/12/2026

`cmd/rui-lambda` agora carrega `RUI_CURSOR_KEY_SECRET_ARN` no Secrets Manager. O valor pode ser uma chave base64 ou JSON com `current` e `previous`; o cache por instância conserva chaves anteriores para rotação sem invalidar operações pendentes. O bootstrap `POST /api/v1/session` inicializa a conta DynamoDB de forma idempotente após JWT Cognito verificado e cria a sessão do dispositivo. O pacote `internal/deletion` fornece removedor Cognito idempotente para o worker de exclusão.

A exclusão completa ainda requer o worker/infraestrutura para bloquear, limpar lotes financeiros e sessões, chamar `AdminDeleteUser`, preservar tombstones contra restauração e resolver backups/retenção. `go test ./...` passou; não houve chamadas AWS, deploy ou provisionamento.

### Renovações tardias — limite demonstrado

`SessionStore.Activity` usa uma única escrita condicional, sem leitura prévia: a sessão só é renovada quando `state=ACTIVE` e `expiresAt > agora`; logout marca `REVOKED`. Isso elimina reativação por estado obsoleto e cobre corridas, pausas locais e revogação concorrente. DynamoDB, porém, não oferece seu relógio para a expressão; o horário pode envelhecer antes da serialização. Portanto, a garantia de rejeitar uma renovação após 20 minutos reais não é demonstrável com DynamoDB sozinho. A documentação de infraestrutura registra as alternativas (margem operacional, autoridade temporal ou Redis/ElastiCache) e seus custos/consequências.

O teste `internal/session/temporal_test.go` demonstra o contraexemplo de rede: uma renovação capturada antes do prazo pode continuar satisfazendo a condição quando a escrita é serializada depois dele. Não há decisão de provisionar Redis ou outro serviço; margem operacional versus autoridade temporal serializável continua pendente.

Os mapas de expressão de `Activity` e `Revoke` foram corrigidos e têm testes próprios; falhas condicionais são diferenciadas de falhas de transporte, que não são convertidas silenciosamente em sessão expirada.
