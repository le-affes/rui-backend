    # Rui — requisitos do backend para infraestrutura AWS

    Análise do código em `C:\Users\leand\Documents\GitHub\rui-backend`, em 19/12/2026. Este documento é uma proposta para alinhamento; não autoriza provisionamento nem afirma que os componentes pendentes estejam implementados.

O backend possui adaptador DynamoDB, handlers financeiros, verificador Cognito, sessões distribuídas, bootstrap idempotente de conta e composição Lambda. A integração de produção é opt-in por configuração e não provisiona nem altera recursos AWS. O servidor `cmd/rui` continua sendo somente o ambiente fictício em loopback.

## Implementação entregue nesta etapa

- `internal/auth/cognito.go` valida JWT Cognito RS256 usando JWKS com cache de 10 minutos, emissor, `exp`, `token_use`, cliente/audiência e identidade derivada de `iss`/`sub`.
- `internal/persistence/dynamo/session.go` grava sessões por dispositivo na tabela de identidade, usa leitura consistente e escritas condicionais para estado, revisão e expiração; atividade automática não é chamada pelo polling.
- `internal/persistence/dynamo/account_guard.go` faz a leitura forte do estado durável da conta.
- `internal/runtime/runtime.go` compõe AWS SDK, repositório financeiro, serviços, Cognito e sessão a partir de variáveis de ambiente.
- `internal/lambdahttp/handler.go` e `cmd/rui-lambda` adaptam API Gateway HTTP API v2 para os handlers HTTP.

As sessões distribuídas rejeitam itens ausentes, revogados ou expirados e não reutilizam o identificador. A condição usa o horário do processo no instante da operação; como documentado na proposta temporal, DynamoDB não oferece predicado de relógio do servidor. Portanto, a garantia de rejeitar uma renovação que atravesse exatamente o prazo real ainda depende de uma autoridade temporal com limites de relógio/atraso aprovados. Essa limitação não é ocultada pelo código.

### Correção de renovação tardia — decisão técnica

`SessionStore.Activity` agora deriva a chave diretamente do token e executa um único `UpdateItem` condicional: `state = ACTIVE AND expiresAt > :now`. Não existe leitura prévia que possa ser pausada e depois reaplicada. Logout usa a mesma serialização condicional para marcar `REVOKED`; uma sessão terminal nunca retorna a `ACTIVE`. Polling continua usando apenas `Check`.

As expressões agora têm mapas mínimos por operação: `Activity` usa somente `#state`, `#revision`, `#last`, `#expires` e os valores `:active`, `:one`, `:now`, `:expiry`, `:new`; `Revoke` usa somente `#state`, `#revision` e `:active`, `:revoked`, `:one`. Testes verificam ausência de atributos sobrando. Falhas condicionais viram sessão inativa; cancelamento, timeout e falhas de transporte não são mascarados e retornam resultado desconhecido/erro para repetição segura.

O ponto de autorização do backend é a serialização bem-sucedida dessa escrita condicional. Se ela ocorre antes do prazo observado pelo processo, a atividade é aceita; se ocorre depois do prazo que o processo conhece, é rejeitada. Isso garante concorrência de estado, revogação e pausas locais, mas **não garante o prazo em tempo real**: o horário `:now` pode envelhecer entre a chamada e a serialização no DynamoDB, e o DynamoDB não expõe seu relógio em uma expressão condicional. Relógios divergentes, partições de rede e respostas perdidas permanecem dentro dessa limitação. Uma resposta perdida deve repetir a mesma operação; não se cria uma nova autorização depois de terminal.

Não há correção apenas no código que prove a regra de “processada depois da expiração” em tempo real usando somente DynamoDB. Alternativas concretas para infraestrutura:

1. **Aceitar uma margem operacional**: relógio NTP monitorado, margem conservadora e limite de atraso documentado. Não acrescenta recurso pago, mas não oferece garantia absoluta.
2. **Autoridade temporal serializável**: serviço que amostre tempo confiável e grave a decisão de admissão/fencing atomicamente. Oferece a semântica aprovada, porém exige componente adicional, alta disponibilidade, observabilidade e custo a dimensionar pela taxa de atividade/admissão.
3. **Datastore com relógio e script atômico**, como Redis/ElastiCache: `TIME` + Lua pode serializar expiração e revogação, mas acrescenta cluster pago, operação, persistência, recuperação e ainda requer registro durável da admissão no DynamoDB.

API Gateway authorizer ou Lambda isoladamente não resolve a corrida: ambos também precisam serializar a decisão com a escrita/relógio e podem sofrer atraso entre autorização e persistência.

### Decisão definitiva para publicação

Não será declarada conformidade com o prazo real usando somente DynamoDB. O teste `internal/session/temporal_test.go` reproduz o contraexemplo: o backend captura `T−1s`, a requisição é serializada em `T+1s`, e `expiresAt > :now` continua verdadeiro porque o DynamoDB não conhece `T+1s`. O mesmo teste cobre processo pausado (amostragem após retorno rejeita) e relógios adiantado/atrasado (fronteira muda).

Para o Rui pequeno, a opção de menor custo é **alterar a regra para uma margem operacional documentada**, com NTP monitorado, relógio monotônico, margem conservadora e limite mensurável de atraso. Isso não satisfaz a frase estrita “processada depois da expiração deve ser rejeitada” e precisa de aprovação explícita; não será adotado silenciosamente.

Se a frase estrita for inegociável, a alternativa recomendada é uma autoridade temporal serializável. Ela deve decidir atividade, revogação e admissão em um ponto único com tempo confiável, emitir um fencing/revision token durável e registrar a admissão na transação financeira. Redis/ElastiCache com `TIME` + Lua é uma implementação possível, mas adiciona cluster pago, IAM, subnets, TLS, persistência, recuperação e sincronização com o DynamoDB. Um Lambda authorizer, API Gateway, TTL, SQS ou Step Functions sem essa serialização não resolve a prova e não deve ser tratado como solução.

Nenhum desses recursos adicionais foi provisionado. A decisão de margem versus autoridade temporal, o limite de relógio/atraso e o orçamento operacional permanecem pendentes com infraestrutura e o centralizador.

Impacto no Terraform: escolhendo margem, não há recurso novo; apenas alarmes de sincronização/saúde e configuração do limite. Escolhendo Redis/ElastiCache, serão necessários cluster ou Serverless, subnets privadas, security group, TLS/KMS, conectividade VPC da Lambda, segredo de autenticação e alarmes. A role precisará somente das permissões de conexão/autenticação aprovadas (`elasticache:Connect`, quando IAM auth for usado) e `kms:Decrypt` para a chave correspondente; a role DynamoDB permanece necessária para o registro durável da admissão. Os custos dependem da capacidade, horas/requests e retenção, e não foram estimados sem volume aprovado.

    ## Execução local com DynamoDB e Cognito reais

    Recursos de teste:

    - Duas tabelas DynamoDB na mesma conta e região, com chaves string `pk` e `sk`: financeira e identidade/controle. O código verifica os estados da conta e lê `SYSTEM / RESTORE_EPOCH` na tabela de identidade.
    - Cognito User Pool e app client de teste separados da produção. Definir cadastro, confirmação, login, recuperação e saída; não distribuir segredo de app client a um navegador público.
    - Identidade IAM de desenvolvimento com credenciais temporárias e acesso restrito aos recursos de teste. As tabelas anteriormente informadas são `rui-test-data` e `rui-test-identity` em `us-east-1`; confirmar configuração e acesso antes de usar na nova integração.
    - Origem CORS local explícita e contas e dados exclusivamente fictícios.

    Adaptações no código:

    1. Criar composição local separada do servidor fictício para carregar região e nomes das tabelas por configuração e conectar repositório DynamoDB, serviços, handlers, verificador Cognito e armazenamento de sessão.
    2. Implementar verificação de JWT Cognito: assinatura e JWKS, emissor, expiração, `token_use`, cliente e, quando aplicável, audiência e escopos. Derivar a identidade do emissor e `sub` verificados; não confiar em e-mail ou identificador fornecido pelo cliente. Tratar cache e rotação das chaves públicas. [AWS: verificar JWT](https://docs.aws.amazon.com/cognito/latest/developerguide/amazon-cognito-user-pools-using-tokens-verifying-a-jwt.html).
    3. Definir inicialização financeira e categorias padrão após confirmação do cadastro, de forma segura e idempotente. A inicialização existente não cria usuário Cognito.
    4. Adaptar o frontend para credenciais Cognito e sessão por dispositivo. Os endpoints `/_dev/*` e as senhas fictícias não são autenticação real.

    O executável atual não conecta as tabelas reais nem Cognito. JWT válido, por si só, não comprova sessão ativa.

    ## Sessões distribuídas e sincronização

    Proposta: registros DynamoDB por identidade e dispositivo, na tabela de identidade existente ou em tabela dedicada. Definir a escolha considerando isolamento, retenção, restauração e transações. Cada registro deverá vincular a sessão à identidade verificada e conter estado, revisão e horário de atividade/expiração, protegendo o segredo da sessão.

    - Validar JWT, estado durável da conta e sessão do dispositivo em cada requisição protegida.
    - Apenas `POST /api/v1/session/activity`, após interação do usuário, renova a atividade. Polling de `GET /api/v1/sync/revision` e consultas automáticas não renovam.
    - Coordenar atividade, revogação e estado da conta por revisões e condições. Uma atualização atrasada não pode reativar sessão expirada ou revogada.
    - TTL DynamoDB serve somente para limpeza posterior; não aplica o prazo de 20 minutos, pois a exclusão é assíncrona. [AWS: TTL](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/TTL.html).

    **Questão de segurança aberta:** comparar a expiração com um horário calculado antes do envio ao DynamoDB não prova, por si só, que a sessão estava ativa quando uma escrita atrasada chegou ao banco. Definir relógio, atraso máximo, requisições em voo e protocolo que impeça reativação; implementar e testar antes de expor a API. Decidir se a validação da sessão participa atomicamente das transações financeiras. A sessão em memória atual não coordena instâncias.

    Testar fronteira dos 20 minutos, polling contínuo, dispositivos independentes, revogação concorrente, chamada atrasada, falha de rede e bloqueio da conta durante operação.

    ### Proposta detalhada de protocolo de sessão

    Esta seção é uma proposta para discussão; não está implementada nem aprovada para produção. A recomendação inicial é armazenar sessões na tabela de identidade e incluir sua validação nas transações financeiras. O ponto de expiração diante de atrasos permanece aberto e bloqueia a afirmação de que o protocolo cumpre integralmente a regra dos 20 minutos.

    #### Registro e escolha de tabela

    Cada sessão representa um dispositivo e contém identificador de sessão protegido, emissor e sujeito verificados, estado `ACTIVE` ou `REVOKED`, revisão, `lastActivity`, `expiresAt`, época de restauração e TTL para limpeza posterior. O cliente mantém um segredo de sessão aleatório e o envia com o token Cognito. Não usar um identificador de usuário enviado pelo cliente como autoridade.

    | Opção | Vantagens | Cuidados |
    | --- | --- | --- |
    | Tabela de identidade, recomendação inicial | Menos recursos e agrupamento das sessões por identidade; facilita consultar e remover sessões da conta. | Conciliar IAM, carga, TTL, backups e restauração de sessões efêmeras com os marcadores duráveis de identidade e exclusão. |
    | Tabela própria | Permite separar IAM, capacidade, TTL e operação. | Acrescenta recurso e coordenação na exclusão e restauração. |

    Ambas permitem transações com a tabela financeira quando estão na mesma conta e região. A escolha depende da política de retenção, proteção dos marcadores de exclusão e época de restauração. Transações não garantem atomicidade equivalente entre regiões de uma global table. [AWS: limites do DynamoDB](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/Constraints.html).

    #### Criação e consultas

    Após login Cognito verificado, conferir de forma consistente a conta ativa, gerar segredo aleatório novo para o dispositivo e gravar condicionalmente a sessão ativa, com revisão inicial e prazo de 20 minutos. Uma sessão expirada não é recuperada reutilizando seu identificador; um novo login cria outra sessão.

    Em consultas e em `GET /api/v1/sync/revision`, validar JWT, conta, sessão e época; negar acesso para conta bloqueada ou sessão ausente, expirada ou revogada. Essas requisições não atualizam atividade. Para leitura financeira paginada, manter a conferência da revisão global antes e depois da coleta: uma `Query` paginada não constitui fotografia transacional. [AWS: isolamento de transações](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/transaction-apis.html).

    Uma consulta autorizada pode ainda estar em execução quando ocorre logout, bloqueio ou expiração. Uma segunda conferência antes da resposta reduz a janela, mas não garante que nenhuma resposta termine depois da revogação. Recomenda-se que revogação impeça novas autorizações; a semântica de respostas em voo precisa de aprovação.

    #### Atividade, atrasos e limite de relógio

    Somente `POST /api/v1/session/activity`, em resposta a interação do usuário, tenta renovar a atividade. A proposta exige sessão e conta ativas, revisão esperada e época vigente em operação condicional; ela incrementa a revisão e atualiza os horários. Em conflito, reler de forma limitada, sem converter sessão revogada em ativa. Polling, sincronização e consultas automáticas nunca chamam a rota.

    **Limitação decisiva:** se a aplicação consulta a sessão às 12h19min59s e envia uma renovação com esse horário, mas a escrita só chega ao DynamoDB depois de 12h20min, uma condição usando o horário antigo pode passar caso nada tenha alterado o item. A revisão condicional detecta escritas concorrentes, mas não detecta a passagem do tempo por si só. Portanto, esse procedimento isolado não comprova que uma sessão expirada nunca será reativada.

    Antes de implementar, definir e validar com infraestrutura um protocolo com premissas temporais explícitas, incluindo desvio de relógio, atraso máximo verificável e tratamento de resultados desconhecidos. Margem conservadora sem limite de atraso comprovado reduz a janela, mas não a elimina. Expirar antes de 20 minutos pode alterar o comportamento aprovado e requer decisão do centralizador. TTL é apenas limpeza assíncrona, nunca controle de acesso. [AWS: TTL](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/TTL.html).

    #### Revogação, exclusão e restauração

    Logout deve alterar condicionalmente o registro para `REVOKED` e avançar sua revisão. Renovação e escrita financeira exigem estado ativo. Se a revogação for serializada antes da outra operação, esta falha; se a escrita financeira for serializada primeiro, sua resposta ainda pode chegar depois do logout. Repetir revogação deve ser seguro, e identificadores de sessão não devem ser reutilizados.

    O bloqueio durável da conta deve ser verificado com a sessão. Após bloqueio, negar novas autorizações e escritas, mesmo com JWT válido. Limpar sessões em lotes retomáveis; isso não substitui o bloqueio. Após restauração, antes de liberar acesso, aplicar nova época, reconciliar bloqueios de contas excluídas e invalidar sessões anteriores. A política de backups e retenção depende de infraestrutura.

    #### Validação em transações financeiras

    Recomenda-se incluir a sessão nas transações que alteram dados financeiros, junto das verificações de conta ativa e época já existentes. A transação deve verificar estado e versão aplicáveis da sessão. Uma revogação ou bloqueio serializado antes da transação impede seu commit; uma escrita serializada antes da revogação pode concluir mesmo que a resposta chegue depois.

    Essa condição não resolve sozinha a expiração por tempo quando o horário fornecido à transação envelhece. Ela também acrescenta leituras, contenção e custo, que devem ser medidos com dados fictícios. Para leituras, verificar sessão e conta antes da coleta e, quando apropriado, antes da resposta, reconhecendo a limitação de requisições em voo. [AWS: isolamento e conflitos](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/transaction-apis.html).

    #### Decisões e testes antes de implementar

    1. Decidir se nenhum commit pode ocorrer depois do prazo ou se basta autorização antes dele, preservando a regra de não reativar sessão expirada.
    2. Definir limites verificáveis de desvio de relógio e entrega, e comportamento quando forem desconhecidos.
    3. Decidir se uma resposta ou escrita autorizada antes do logout pode concluir depois.
    4. Escolher tabela, TTL, IAM e proteção da época de restauração; definir invalidação de sessões restauradas e bloqueios duráveis.
    5. Medir custo e contenção da verificação por transação e definir frequência apropriada da atividade.
    6. Testar exatamente os 20 minutos, polling contínuo, dois dispositivos, renovação e revogação concorrentes, atraso antes da gravação, conflito, falha de rede, resultado desconhecido, bloqueio da conta, restauração e leituras em voo.

    ### Atualização de decisões aprovadas — 20/12/2026

    Uma operação autorizada com sessão ativa pode terminar após expiração ou logout. Uma sessão expirada ou revogada nunca pode ser reativada; renovação atrasada deve ser rejeitada. Estas decisões substituem a questão aberta anterior sobre se operações autorizadas podem terminar depois. A exigência de impedir operações após bloqueio de conta para exclusão deve ser conciliada separadamente; logout não é sinônimo de exclusão de conta.

    #### Proposta: admissão em uma autoridade temporal serializável

    Para garantir a rejeição de renovação atrasada sem supor um limite de rede, é necessária uma autoridade de sessão que tome uma decisão atômica com tempo confiável no seu próprio ponto de serialização. Ela controla exclusivamente admissão, atividade, expiração e revogação de cada sessão; DynamoDB pode conservar registros e resultados, mas uma atualização atrasada no DynamoDB não pode, por si só, restaurar autorização. Não há componente com essas garantias implementado atualmente no Rui. Sua tecnologia, recuperação, alta disponibilidade e eventual custo exigem avaliação e aprovação de infraestrutura antes de implementação.

    **Premissas obrigatórias:** a autoridade verifica tempo no ponto de decisão, fornece ordem única e durável por sessão, impede líderes antigos e mensagens atrasadas de criar ou reativar estado, nunca usa como relógio a data do dispositivo nem o horário fornecido numa requisição antiga, e falha fechada quando tempo, liderança, persistência ou resultado são incertos. A recuperação após falha ou restauração deve reconstruir estados terminais e bloqueios antes de voltar a autorizar. Relógios físicos têm erro: a garantia em relação a 20 minutos reais depende de limites de desvio aprovados e monitorados; tempo exato sem qualquer premissa de relógio não é demonstrável.

    1. **Criação:** depois do JWT Cognito verificado e da conferência de conta ativa, a autoridade cria uma sessão por dispositivo, com identificador aleatório nunca reutilizado, estado ativo, última atividade e prazo de 20 minutos. O segredo e a identidade ficam vinculados. Criação e confirmação precisam ser duráveis antes de autorizar.
    2. **Admissão de operação:** a autoridade serializa o pedido com atividade, expiração, revogação e bloqueio, verifica a identidade, a conta e que seu relógio confiável é estritamente anterior ao prazo. Quando aceita, registra decisão durável vinculada à identidade, sessão, operação, método, recurso, corpo e chave idempotente. Uma decisão não pode ser transferida ou modificada. Polling de sincronização apenas consulta; não registra atividade.
    3. **Operação já admitida:** uma operação financeira admitida enquanto a sessão estava ativa pode terminar após expiração ou logout, como aprovado. Sua execução deve confirmar o registro de admissão e a idempotência na transação; não deve exigir que a sessão permaneça ativa no commit, pois isso descartaria operações admitidas antes do logout. As condições existentes de conta ativa e época de restauração permanecem, sujeitas à política separada de exclusão.
    4. **Renovação:** apenas interação explícita solicita atividade. A autoridade reavalia estado e tempo atuais no ponto atômico de decisão; se expirou, foi revogada ou o tempo não é confiável, rejeita e não avança o prazo. Mensagem antiga jamais deve ser aplicada usando horário capturado antes do atraso. Expiração e revogação são terminais para aquele identificador; novo login cria outra sessão.
    5. **Logout:** a autoridade serializa a revogação com admissões e renovações. Depois dela, não emite novas admissões nem aceita atividade, mas operações anteriormente admitidas podem terminar. Repetir logout é idempotente.
    6. **Resultado desconhecido:** não presumir fracasso. Consultar o registro durável com a mesma identidade, chave e conteúdo; uma admissão já confirmada pode ser retomada conforme a decisão aprovada. Se não for possível comprovar a admissão anterior, não criar uma nova após expiração/logout. Uma mesma chave com conteúdo diferente é conflito. A janela nativa de idempotência do DynamoDB não substitui a retenção durável definida para o produto.

    **Limite importante:** uma simples leitura forte e um `UpdateItem` ou `TransactWriteItems` com `expiresAt > :agora`, onde `:agora` foi calculado antes de enviar, não garantem rejeição de escrita atrasada depois do prazo. Condição de revisão e revogação resolve a disputa entre escritas, não a passagem do tempo. Cancelamento ou timeout do cliente não prova que o DynamoDB não concluirá a operação. TTL é assíncrono e serve apenas à limpeza. [AWS: TTL](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/TTL.html); [AWS: transações e janela de idempotência](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/transaction-apis.html).

    **Relação com a recomendação anterior:** exigir `state=ACTIVE` da sessão na transação financeira na hora do commit não é necessário para a política recém-aprovada e pode rejeitar uma operação já admitida antes do logout. O desenho de concessão durável e o guard da conta precisam ser especificados, implementados e testados para manter atomicidade e isolamento sem confundir admissão anterior com nova requisição.

    #### Testes de aceitação antes da implementação

    - Fronteira controlada em T−ε, T e T+ε: atividade só aceita antes de T; chamada processada depois de T é recusada mesmo se enviada antes.
    - Requisições financeiras admitidas antes da expiração ou logout podem concluir depois; nova admissão após qualquer evento terminal é recusada.
    - Corridas entre atividade, expiração e logout em todas as ordens; sem retorno ao estado ativo após terminal.
    - Mensagens atrasadas e reordenadas, clock fora dos limites, falha e retorno de liderança, processo pausado, retomada de instância antiga e fencing: nenhum caminho usa uma renovação tardia para autorizar.
    - Resposta perdida antes e depois de admissão e de commit financeiro: resolver por registro durável e chave original; chave igual com conteúdo diferente falha; sem comprovação da admissão não iniciar nova operação após terminal.
    - Dispositivos e usuários isolados; polling contínuo não renova; teste de restauração invalida sessões e reimpõe bloqueios antes de autorizar.
    - Exclusão de conta em paralelo, expiracão de TTL, indisponibilidade da autoridade, sobrecarga e custo; falha fechada e nenhuma conclusão falsa sobre exclusão.

    **Decisões pendentes:** tecnologia da autoridade e prova de suas garantias, limites de tempo e desvio, gravação e retenção das admissões, proteção das chaves de sessão, semântica de operações já admitidas quando a conta entra em exclusão, topologia e custo, teste de falha/recuperação, e coordenação com infraestrutura e centralizador.

    ## API no Lambda

    Recursos propostos:

    - API Gateway com integração Lambda e CORS restrito às origens aprovadas.
    - Lambda Go para a API, com role própria e acesso restrito aos recursos necessários.
    - CloudWatch Logs, métricas, retenção e alarmes; não registrar dados financeiros, senhas, tokens ou cabeçalhos sensíveis.
    - Opcionalmente, JWT authorizer no API Gateway para validação inicial Cognito. O backend continua responsável por sessão, estado da conta e autorização.

    Criar ponto de entrada Lambda e adaptador entre eventos API Gateway e handlers HTTP; `cmd/rui` atual é apenas servidor local fictício. Definir formato de evento, rotas, cabeçalhos, corpos, erros, CORS e limites de tempo e tamanho, especialmente para exportação JSON v1. Carregar configuração e segredos com segurança, reutilizar clientes AWS quando apropriado e não depender da memória de uma instância para sessão ou dados. Testar múltiplas instâncias, reinicialização e resultados desconhecidos.

    A role da API precisará das ações DynamoDB pertinentes aos itens acessados — `GetItem`, `Query`, `PutItem`, `UpdateItem`, `DeleteItem`, `TransactGetItems` e `TransactWriteItems` — limitadas às tabelas e operações aprovadas. `ConditionCheck` é uma operação dentro de `TransactWriteItems`, não uma ação IAM separada. Definir timeout, memória, concorrência e limites após testes.

    ## Criptografia e segredos

    - Definir TLS até a API, criptografia em repouso de tabelas e backups e política de chaves AWS KMS.
    - Guardar chaves de cursores e revisões em serviço apropriado, como Secrets Manager ou SSM Parameter Store SecureString, com IAM restrito e descriptografia KMS somente quando necessária.
    - Carregar a chave atual e as anteriores aceitas de maneira consistente entre instâncias. O código já suporta chaves anteriores; mantê-las enquanto cursores válidos ou operações de resultado desconhecido possam precisar delas. Definir distribuição, cache, rotação, emergência e auditoria.
    - Não colocar segredos em código, arquivos versionados ou logs.

    ## Exclusão de conta e restauração

    O código já oferece bloqueio e limpeza financeira retomável e interface para remoção de identidade. Falta orquestração durável entre DynamoDB e Cognito. Definir worker ou orquestrador idempotente que:

    1. Bloqueie duravelmente a conta e impeça novas sessões e gravações.
    2. Remova dados financeiros e sessões em lotes, com repetição segura após falhas.
    3. Remova ou desabilite a identidade Cognito e trate respostas desconhecidas.
    4. Preserve bloqueio durável e impeça reintrodução após restauração.
    5. Só declare conclusão quando dados aplicáveis forem removidos e pendências de retenção estiverem resolvidas.

    Se o worker usar `AdminDeleteUser`, precisa de `cognito-idp:AdminDeleteUser` restrito ao User Pool correto. `DeleteUser` usa access token e escopo do usuário, não IAM; essa escolha altera a retomada após o fim da sessão. [AWS: exclusão de usuários Cognito](https://docs.aws.amazon.com/cognito/latest/developerguide/how-to-manage-user-accounts.html).

    Definir retenção e remoção em backups, proteção do marcador fora do conjunto restaurado, mudança da época de restauração e reconciliação antes de liberar acesso. Não declarar exclusão completa enquanto houver dados ou pendências de retenção. Definir tratamento de leituras e requisições em voo durante o bloqueio.

    ## Estado implementado para o executor de infraestrutura — 20/12/2026

    O backend agora contém a composição de produção, sem provisionamento: verificador Cognito RS256 via JWKS (`internal/auth/cognito.go`), sessões por dispositivo no DynamoDB (`internal/persistence/dynamo/session.go`), composição (`internal/runtime/runtime.go`) e entrada API Gateway HTTP API v2 (`cmd/rui-lambda` e `internal/lambdahttp`). `cmd/rui` continua exclusivamente fictício e restrito a loopback.

    A Lambda exige `RUI_DATA_TABLE`, `RUI_IDENTITY_TABLE`, `RUI_COGNITO_ISSUER`, `RUI_COGNITO_CLIENT_ID` e `RUI_CURSOR_KEY_SECRET_ARN`. O segredo retornado pelo ARN pode ser uma chave base64 ou JSON `{ "current": "...", "previous": ["..."] }`; a chave atual e até quatro anteriores são mantidas para não invalidar cursores e operações pendentes durante rotação. O carregamento é cacheado por cinco minutos por instância. A região vem da configuração padrão do SDK. Segredos e credenciais não devem ser versionados nem registrados.

    Para o Terraform: duas tabelas DynamoDB com `pk`/`sk` string, User Pool e App Client Cognito, Lambda Go, API Gateway HTTP API v2, CloudWatch Logs com retenção, KMS e Secrets Manager. A role da API precisa de `secretsmanager:GetSecretValue` restrito ao ARN do segredo e, se houver KMS customizada, `kms:Decrypt` somente para essa chave; também precisa de `dynamodb:GetItem`, `Query`, `PutItem`, `UpdateItem`, `DeleteItem`, `TransactGetItems` e `TransactWriteItems`, limitadas às tabelas. API Gateway precisa invocar a Lambda. Exclusão deve usar role separada, incluindo `cognito-idp:AdminDeleteUser` apenas no User Pool correto.

    A sessão rejeita itens ausentes, expirados ou revogados e não reutiliza identificadores. O DynamoDB não oferece relógio do servidor: a condição `expiresAt > agora` usa o horário do processo. Sem limites aprovados de desvio e atraso, não há prova de rejeição no instante exato de 20 minutos para mensagens atrasadas; TTL é apenas limpeza. Operações admitidas enquanto ativas podem terminar após logout/expiração, conforme decisão aprovada.

    O bootstrap `POST /api/v1/session` verifica o JWT, inicializa identidade, META e categorias padrão com `InitializeAccount` idempotente por identidade/época e só então cria a sessão do dispositivo. Uma identidade marcada `DELETING` nunca é recriada, inclusive após restauração.

    A exclusão é retomável: bloquear identidade e META como `DELETING`, limpar a partição financeira e as sessões em lotes condicionais, chamar `AdminDeleteUser` de forma idempotente (usuário ausente é sucesso) e preservar o tombstone fora da partição restaurável. A conclusão global não deve ser declarada até resolver Cognito, dados, backups e retenção; restauração precisa reaplicar época e tombstones antes de autorizar.

    Dependem ainda de infraestrutura: Terraform, Cognito provisionado, política de backups/restauração, worker durável de exclusão coordenada, retenção de idempotência e testes AWS de produção. `go test ./...` passou localmente; nenhum recurso AWS foi provisionado ou alterado.

    ## Decisões para infraestrutura e backend

    | Tema | Decisões pendentes |
    | --- | --- |
    | Ambientes | Contas, região, tabelas e User Pools de teste e produção; identidade restrita para testes. |
    | Sessões | Tabela, concorrência e relógio, revogação, requisições em voo e atomicidade com escritas financeiras. |
    | Gateway e Lambda | Tipo de API, authorizer, formato de evento, CORS, limites de exportação, timeout e concorrência. |
    | Chaves | Secrets Manager ou Parameter Store, KMS, distribuição, rotação e prazo das versões anteriores. |
    | Exclusão e restauração | Worker, marcadores duráveis, retenção, backups e reconciliação antes de restaurar acesso. |
    | Capacidade | Modo de capacidade, limites e alarmes; medir crescimento de regras, registros idempotentes e paginação. |
    | Permissões | Roles separadas e de menor privilégio para API, exclusão, testes e restauração. |

    Cada página financeira DynamoDB recompõe atualmente toda a partição e confere a revisão global; alterações concorrentes podem invalidar leituras e impedir progresso. Não há medição real de custo ou latência nesta proposta. Definir política de retenção dos registros idempotentes e protocolo seguro de compactação do histórico antes de removê-los.
