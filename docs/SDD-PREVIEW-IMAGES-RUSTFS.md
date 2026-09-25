# SDD — Imagens de preview e favicons no RustFS

> Software Design Document. Status: **draft**
>
> Kind: feature

## Goal

O worker de preview, ao pesquisar um link, baixa a imagem (`og:image`) e o favicon e o backend grava os bytes no RustFS. O que fica na linha — e o que o cartão carrega — é só um caminho `/api/files/…`. A biblioteca deixa de depender do site de origem para mostrar a capa ou o ícone.

## Actors

- O worker de preview (`internal/preview`), único escritor em segundo plano dessas duas imagens.
- O proxy de arquivos (`/api/files/…`), que serve os bytes do RustFS.
- O cartão, a pasta e o favicon no SPA, que só pintam o que já está no proxy.

## In scope

- Baixar `og:image` e favicon com o mesmo cliente HTTP do preview (o dialer SSRF que já existe). Não nasce um segundo `http.Client`.
- Regravar com `imageopt.OptimizeForStore` antes do upload (teto de 50 MP, reencode). Bytes que não decodificam não são gravados crus.
- ICO entra na frente do decodificador, em `internal/imageopt`, sem módulo novo. O arquivo pode trazer várias imagens. Vale a primeira que decodificar (PNG já embutido, ou o bitmap antigo). Essa imagem segue o mesmo `OptimizeForStore`. O contêiner ICO não é gravado. Se nenhuma imagem de dentro decodificar, o favicon falha como qualquer outro download.
- Publicar com `linkimage.Store`. A capa usa o prefixo `images`. O favicon usa o prefixo `favicons`.
- `linkimage.LocalKey` passa a aceitar `favicons/`, no mesmo formato que `images/` e `screenshots/`, para a troca poder apagar o objeto anterior.
- O backup que já existe lista `favicons/` do mesmo jeito que `images/` e `screenshots/`. O ZIP leva o objeto, a restauração remapeia o id e reescreve `favicon_url`. Sem isso o snapshot deixa de ser completo.
- Leitura do corpo limitada a 5 MiB. Acima disso o download falha.
- `og_image_url` e `favicon_url` persistidos são só `/api/files/…`, ou vazios. Uma URL `http://` ou `https://` não é gravada.
- Linha que já tem URL remota nesses campos entra na próxima passagem do worker: o sweep marca esse conjunto como `pending` (lote limitado, o mesmo teto da recuperação que já existe) e a fila atual processa. Não há job novo nem varredura sem limite.
- Atalho “já tem imagem”: só vale quando `og_image_url` é `/api/files/…` e o favicon é local ou vazio. URL remota em qualquer um dos dois não encerra o trabalho.
- Falha ao baixar ou regravar a capa: a URL remota não é gravada; o worker segue o screenshot que já existe para página sem `og:image` (host público, mesmos limites). Se o screenshot também falhar, a capa fica vazia e o cartão usa o ícone.
- Falha ao baixar ou regravar o favicon: `favicon_url` fica vazio. Não há screenshot no lugar do favicon.
- Falha do fetch HTML, antes de resolver as URLs, não apaga capa nem favicon. O status vai para `failed` e o sweep limitado tenta de novo.
- Troca de um objeto local anterior só apaga a chave depois que a publicação no banco sucede. URL remota anterior não é chave de objeto; não se tenta apagá-la.
- O SPA (cartão, miniatura de pasta, favicon) só usa `/api/files/…` ou `blob:` (arquivo que a pessoa acabou de escolher). URL absoluta externa não vira `src`.
- A resposta de metadados da criação do link continua devolvendo título e descrição. Não devolve URL remota de imagem nem de favicon para o navegador pintar.
- O bloqueio só de `opengraph.githubassets.com` sai. A regra geral (só caminho local) cobre esse host.
- Documentar o contrato em `docs/INVARIANTS.md` e no trecho de preview de `docs/ARCHITECTURE.md`.

## Out of scope

- Espelhar outras mídias (capa de nota, anexo, oEmbed de vídeo).
- Guardar SVG, ou gravar ICO sem reencode. SVG recusado continua sendo falha de favicon. ICO só passa se a primeira imagem de dentro for regravada.
- Novo endpoint HTTP. Quem grava é o worker, com o uploader que ele já tem.
- Backfill solto fora da fila de preview, ou reprocessar linha cuja capa e favicon já são `/api/files/…`.
- Mudar o screenshot em si (quando roda, como captura, onde grava).

## Contracts

Persistido em `link.og_image_url` e `link.favicon_url`:

- vazio, ou
- caminho `/api/files/images/{id}.{uuid}.{ext}` para a capa buscada ou enviada à mão, `/api/files/screenshots/…` para o screenshot que já existe, `/api/files/favicons/{id}.{uuid}.{ext}` para o favicon.

Nunca `http://` nem `https://` depois que o worker passou por essa linha.

Download da imagem: GET da URL resolvida pelo fetch de HTML, no cliente seguro do preview, no máximo 5 MiB, depois `OptimizeForStore` e `linkimage.Store`.

Metadados (`POST /api/links/url-metadata`): `title` e `description` como hoje. `og_image_url` e `favicon_url` na resposta vão vazios. O navegador não recebe o endereço do site para montar um `<img>`.

Cartão e favicon: `src` só se o valor for `/api/files/…` (com o `fx=` de geração que já existe) ou `blob:`.

## Invariants

- INV-076 e INV-077: não gravar original que o `imageopt` recusou; screenshot e upload manual continuam no mesmo reencode.
- INV-078: apagar o objeto velho só depois da publicação. Falha de publicação apaga só a chave nova.
- INV-079 e INV-080: o download da imagem usa o dialer do preview, checado duas vezes. Sem cliente HTTP paralelo.
- INV-081: sumiço de objeto local continua rearmando o preview. Esta feature não alarga o sentinela.
- INV-083: screenshot continua fallback. Passa a valer também quando a `og:image` existia na página mas os bytes não puderam ser guardados.
- INV-087: o fetch de metadados segue o mesmo `preview.Fetcher`.

## Done when

- Um link novo cuja página tem `og:image` e favicon fica com as duas URLs em `/api/files/…`, e os bytes estão no RustFS. O HTML do cartão não aponta para o host de origem. O proxy entrega `GET /api/files/favicons/…` com a mesma posse de link que `images/`.
- Uma restauração realinha `favicon_url` para o id novo e o objeto está no bucket nesse id.
- Uma linha antiga com `https://opengraph.githubassets.com/…` (ou qualquer `https` de imagem/favicon), na passagem do worker, troca para caminho local ou fica vazia. Não permanece a URL remota.
- Download da capa que falha não grava a URL remota e ainda tenta o screenshot nas condições que o screenshot já exige.
- Download do favicon que falha deixa `favicon_url` vazio. Um `.ico` cuja primeira imagem decodifica vira arquivo regravado em `/api/files/favicons/…`. Um `.ico` sem imagem decodificável, e qualquer SVG, deixam o favicon vazio.
- A resposta de metadados não traz URL remota de imagem nem de favicon.
- Testes novos nascem vermelhos e ficam verdes. A suíte que já existia na branch de trabalho continua verde.
