# Faxina

Programa para Windows que analisa as unidades de armazenamento que você escolher e lista tudo o que pode ser apagado sem perder nada importante.

![Ícone](build/icon.png)

## O que ele faz

- Mostra todas as unidades (internas e removíveis). Você escolhe quais analisar, e ele percorre cada uma por completo.
- Separa o que encontrou em três níveis:
  - **Seguro**: caches e temporários que os programas recriam sozinhos.
  - **Provavelmente seguro**: instaladores antigos na pasta Downloads, downloads incompletos, `node_modules` parados há meses, caches que serão baixados de novo.
  - **Revise antes**: arquivos duplicados (comparados pelo conteúdo) e arquivos grandes.
- Verifica: Lixeira, temporários, cache de navegadores (Chrome, Edge, Brave, Vivaldi, Opera, Firefox), Discord, Teams, Slack, Spotify, VS Code, Steam, cache de shaders (DirectX, NVIDIA, AMD), miniaturas, Windows Update, Otimização de Entrega, relatórios de erro, despejos de memória, cache do DaVinci Resolve e da Adobe, caches de npm, Yarn, pip, NuGet, Gradle e Go, logs grandes.
- A aba **Onde está o espaço** mostra as maiores pastas de cada unidade.
- Nada é apagado sem confirmação. Por padrão, arquivos pessoais vão para a Lixeira.
- Nunca mexe na pasta do Windows, em Arquivos de Programas, em AppData (fora dos caches conhecidos), em pastas de jogos nem em repositórios Git. Arquivos do OneDrive que estão só na nuvem são ignorados.
- `Windows.old`, hibernação e limpeza de componentes (WinSxS) são feitos pelas ferramentas oficiais do Windows.

## Instalar

Baixe o instalador **[Faxina-Setup-1.0.0.exe](instalador/Faxina-Setup-1.0.0.exe)** (na página do arquivo, clique em *Download raw file*, o ícone de download no canto direito) e execute. A instalação é só para o seu usuário e não pede administrador.

O programa não tem assinatura digital, então o Windows mostra "O Windows protegeu o computador". Clique em **Mais informações → Executar assim mesmo**.

Para limpar as pastas do sistema, use o botão **Reiniciar como administrador** dentro do programa.

## Como funciona

É um único executável em Go, sem dependências externas. Ele sobe um servidor local em `127.0.0.1` (porta aleatória, protegido por token) e abre a interface (`ui/index.html`, embutida no executável) numa janela do Edge em modo aplicativo. O programa fecha quando a janela é fechada.

| Arquivo | Conteúdo |
|---|---|
| `main.go` | Servidor local, API e controle da janela |
| `scan.go` | Análise das unidades, locais conhecidos, duplicados, arquivos grandes |
| `clean.go` | Limpeza, Lixeira e proteções contra apagar pastas importantes |
| `platform_windows.go` | Chamadas do Windows (unidades, Lixeira, administrador, Explorador) |
| `platform_other.go` | Versão simplificada para testar no Linux/macOS |
| `ui/index.html` | Interface |
| `build/` | Ícone, manifesto, recursos e script do instalador (NSIS) |

## Compilar

No Linux, com Go, `nsis` e `binutils-mingw-w64-x86-64`:

```bash
./build.sh
```

Gera `build/Faxina.exe` e `build/Faxina-Setup-1.0.0.exe`.

No Windows, só o executável: `go build -ldflags "-H windowsgui" -o Faxina.exe .` (o `rsrc_windows_amd64.syso` já traz ícone e manifesto).

Para testar no Linux sem janela:

```bash
FAXINA_TEST_ROOT=/caminho/de/teste FAXINA_TOKEN=teste go run . -no-window -port 8765
# abra http://127.0.0.1:8765/?t=teste
```
