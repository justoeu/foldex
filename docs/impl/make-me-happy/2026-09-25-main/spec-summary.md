# Resumo — imagens de preview no RustFS

O worker baixa capa e favicon com o cliente seguro que já busca o HTML, regrava e grava no RustFS. A linha e o cartão só conhecem `/api/files/…`.

Capa em `images/`. Favicon em `favicons/`. ICO: primeira imagem interna, depois a mesma regravação. SVG não entra. Falha da capa não guarda URL remota e tenta o screenshot atual. Falha do favicon deixa o campo vazio.

Linhas que ainda apontam para `http(s)` voltam a `pending` em lote, pela fila que já existe. Quem já é local não é reprocessado. Metadados de criação não devolvem URL de imagem. Sem endpoint novo e sem cliente HTTP novo.
