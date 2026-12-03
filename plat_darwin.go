//go:build darwin

// AcessoFast — agente: camada de plataforma, lado macOS.
//
// Mesma lista de funcoes do plat_windows.go, implementada com o que o macOS tem:
//
//	servico SCM          -> LaunchDaemon (launchctl)
//	ACL por icacls/SID   -> dono root + modo 0700
//	GetExtendedTcpTable  -> lsof
//	GetProcessTimes      -> ps -o lstart
//	tarefa agendada      -> kickstart adiado (o launchd tem KeepAlive)
//
// O resto do agente (deteccao de sessao, matricula, rotacao de senha, auto-update)
// e o MESMO codigo que roda no Windows: a regra vive nos arquivos comuns, so a
// leitura do sistema muda aqui.
//
// ---------------------------------------------------------------------------
// COLETA DE CAMPO — 20/08/2026, MacBook Pro (macOS 26.5.2, arm64), RustDesk 1.4.9
//
// O que ficou PROVADO em maquina real:
//
//   - Os marcadores de sessao EXISTEM no macOS, no mesmo formato do Windows e
//     vindos do mesmo lugar do fonte:
//     [.. -03:00] DEBUG [src/server/connection.rs:1377] #899 Connection opened from 192.168.35.148:50328.
//     A deteccao de sessao do agente vale nos dois sistemas.
//
//   - O log NAO fica numa subpasta "server", como no Windows. Fica na RAIZ de
//     ~/Library/Logs/<AppName>/. As subpastas que existem (cm/, check-hwcodec-config/)
//     NAO tem os marcadores.
//
//   - A config fica em ~/Library/Preferences/com.carriez.<AppName>/.
//
//   - O `ps` responde no IDIOMA da maquina: naquele Mac, "qui 20 ago 17:40:23 2026".
//     Por isso o comando roda com LC_ALL=C (ver clientProcStartTime).
//
// Da PRIMEIRA COMPILACAO do cliente branded para macOS (26/08) e do fonte do
// RustDesk 1.4.9:
//
//   - o bundle sai /Applications/AcessoFast.app, com o executavel em
//     Contents/MacOS/AcessoFast e o custom_.txt ao lado dele;
//   - os rotulos do launchd sao com.carriez.AcessoFast_service (daemon root) e
//     com.carriez.AcessoFast_server (agente da sessao grafica) — ver abaixo;
//   - o identificador do bundle e nosso (br.com.acessofast.client), separado do
//     RustDesk oficial, o que mantem as permissoes de tela e acessibilidade
//     separadas das dele.
//
// CONFIRMADO EM SESSAO REAL (01/09/2026, cliente branded, Mac arm64, conexao vinda
// de um Windows): o log recebe os mesmos marcadores do Windows, inclusive a linha
// que o nosso patch injeta —
//
//	#1641 Connection opened from 192.168.35.111:50307.
//	#1641 peer_id 307871329
//	#1641 Connection closed: Peer close
//
// ou seja, deteccao de sessao e auto-adocao valem no macOS sem mudanca de regra.
//
// UMA SUPOSICAO MINHA CAIU: eu esperava ver o vinculo ocioso com o rendezvous entre
// os sockets, como no Windows. No macOS ele NAO aparece como TCP ESTABLISHED — a
// maquina ociosa nao tem socket nenhum, e durante a sessao aparece um so, o do peer.
// A regra (ocioso=0, sessao>0) continua valendo, mas por outro caminho.
//
// AINDA POR CONFIRMAR: onde o log cai quando o cliente roda como SERVICO instalado.
// Na coleta o app rodava a partir do DMG montado, sem servico nenhum registrado no
// launchd — entao o que se viu foi o log da sessao do USUARIO. Por isso os globs
// abaixo cobrem tambem /var/root, que e o home do root.
// ---------------------------------------------------------------------------
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// baseDir: equivalente do C:\ProgramData\AcessoFast. /Library/Application Support e
// o lugar do macOS para dado de aplicacao com escopo de MAQUINA (nao de usuario) —
// o agente roda como LaunchDaemon root e a credencial nao pode viver no home de
// ninguem.
const baseDir = "/Library/Application Support/AcessoFast"

// exeSuffix: no macOS o executavel nao tem extensao.
const exeSuffix = ""

// formatosAceitos: o que o auto-update pode instalar aqui. O universal e o formato
// que o nosso build produz (arm64 + Intel no mesmo arquivo); o Mach-O simples entra
// porque um release futuro pode vir de uma arquitetura so.
//
// Isto NAO e teoria: em 01/09/2026 o servidor ofereceu a este agente o .exe do
// Windows, e ele instalou. Ver formato_binario.go.
var formatosAceitos = []string{formatoUniversal, formatoMachO}

// agentLaunchdLabel: rotulo do LaunchDaemon do AGENTE. O .plist instalado pelo .pkg
// usa este mesmo rotulo; se os dois divergirem, o auto-update troca o binario e
// nunca consegue reiniciar o servico.
const agentLaunchdLabel = rotuloDaemonAgente

// Rotulos do launchd do CLIENTE branded. Nao sao chute: saem do fonte do RustDesk
// 1.4.9 (src/platform/macos.rs), que monta os arquivos como
//
//	/Library/LaunchDaemons/{get_full_name()}_service.plist
//	/Library/LaunchAgents/{get_full_name()}_server.plist
//
// com get_full_name() = "{ORG}.{APP_NAME}" (src/common.rs). O ORG e "com.carriez" e
// o build branded NAO o troca; o APP_NAME vem do custom_.txt. Da "com.carriez.AcessoFast".
//
// SAO DOIS, e a diferenca decide como se reinicia cada um:
//
//	_service  LaunchDaemon, roda como root no dominio "system". E o que atende a
//	          tela de login (acesso antes de alguem logar).
//	_server   LaunchAgent, roda na SESSAO GRAFICA do usuario, no dominio
//	          "gui/<uid>". E ELE que recebe a sessao e escreve o log de conexao.
//
// Foi por isso que a coleta de campo (20/08) achou o log em
// /Users/<usuario>/Library/Logs e nao no home do root: quem loga a conexao vive na
// sessao do usuario. Um kickstart em "system/..." nunca alcancaria esse processo.
const (
	clientDaemonLabel = "com.carriez.AcessoFast_service"
	clientAgentLabel  = "com.carriez.AcessoFast_server"
)

// clientAppExe: o binario dentro do bundle. No macOS o cliente e um .app, e o
// executavel de verdade fica em Contents/MacOS — e ele que aceita --get-id e
// --password (confirmado no fonte do RustDesk: --password NAO e Windows-only).
const clientAppExe = "/Applications/AcessoFast.app/Contents/MacOS/AcessoFast"

// clientLogPattern: glob dos logs irmaos, usado pra recuperar a cauda de um log que
// acabou de rotacionar (tailRotacionado, em main.go).
//
// Mais frouxo que o do Windows ("AcessoFast_r*.log") de proposito: no macOS o
// PREFIXO do arquivo depende de quando o custom_.txt foi lido (ver clientServerLogGlobs),
// e um log rotacionado pode ter nascido com o outro nome. Aqui o risco de ser frouxo
// e nulo — a busca ja acontece dentro do diretorio do log corrente.
const clientLogPattern = "*_r*.log"

// ---------------------------------------------------------------------------
// Caminhos do cliente branded
// ---------------------------------------------------------------------------

// clientConfigGlobs: onde procurar a config do cliente pra extrair o rustdesk_id.
//
// COM O CLIENTE BRANDED INSTALADO (coleta de 28/08), a config saiu em
// ~/Library/Preferences/com.carriez.RustDesk/RustDesk.toml — com o nome ANTIGO,
// mesmo o app sendo o AcessoFast. Ver a explicacao em clientServerLogGlobs: o
// diretorio nasce antes de o custom_.txt ser lido.
//
// Por isso cobrimos as DUAS formas. O custo de um glob a mais e zero; o custo de
// procurar so a forma certa e nao achar e o agente sem rustdesk_id.
//
// /var/root e o home do root: e la que a config cai quando quem roda e o daemon.
func clientConfigGlobs() []string {
	var g []string
	for _, home := range homesConfiaveis() {
		for _, marca := range []string{"RustDesk", "AcessoFast"} {
			for _, arq := range []string{marca + ".toml", marca + "2.toml"} {
				g = append(g, home+"/Library/Preferences/com.carriez."+marca+"/"+arq)
			}
		}
	}
	return g
}

// clientServerLogGlobs: o log que carrega os marcadores de conexao.
//
// AQUI O macOS DIFERE DO WINDOWS, e a coleta de campo (20/08/2026) desmentiu o que
// eu tinha deduzido. No Windows os marcadores so existem no log da subpasta
// "server\", e o log da raiz e do lado que CONTROLA — por isso la a busca exige
// server\. No macOS NAO EXISTE essa subpasta: o "#N Connection opened" sai no log da
// RAIZ, ~/Library/Logs/<AppName>/<AppName>_rCURRENT.log.
//
// As subpastas que existem no macOS sao outras — cm/ (o gerenciador de conexoes, que
// loga conn_id e nao os marcadores) e check-hwcodec-config/ (teste de codec) — e
// nenhuma serve. Por isso o glob nomeia o ARQUIVO exato num nivel exato: qualquer
// coisa dentro de subpasta fica de fora sozinha, sem precisar de filtro.
//
// Os dois caminhos: o do usuario logado (onde o cliente roda a sessao grafica) e o do
// root (se o servico instalado gravar no home dele). O agente roda como root e le os
// dois. Qual deles vale com o servico instalado ainda esta por confirmar — na coleta
// o app rodava direto do DMG, sem servico registrado.
// O NOME DO DIRETORIO NAO E O QUE PARECE. Coleta de 28/08, com o cliente branded
// instalado, achou o log em
//
//	/Users/alexandrepaes/Library/Logs/RustDesk/AcessoFast_rCURRENT.log
//	                                  ^^^^^^^^  ^^^^^^^^^^
//	                                  antigo    novo
//
// O fonte monta o caminho como Library/Logs/{APP_NAME} (hbb_common/src/config.rs,
// log_path), entao o diretorio deveria ser AcessoFast. Ele nao e porque o diretorio
// nasce ANTES de o custom_.txt ser lido — quando APP_NAME ainda vale "RustDesk". So
// o nome do ARQUIVO, montado depois, pega o nome novo.
//
// Isso pode mudar sozinho numa atualizacao do RustDesk, nos dois sentidos. Por isso
// cobrimos as quatro combinacoes: a assimetria de hoje, o par coerente antigo e o
// par coerente novo. Errar aqui e o pior defeito possivel deste agente — ele fica
// cego, tudo parece funcionar, e nenhuma sessao e faturada.
func clientServerLogGlobs() []string {
	var g []string
	for _, home := range homesConfiaveis() {
		for _, dir := range []string{"RustDesk", "AcessoFast"} {
			for _, prefixo := range []string{"AcessoFast", "RustDesk"} {
				g = append(g, home+"/Library/Logs/"+dir+"/"+prefixo+"_rCURRENT.log")
			}
		}
	}
	return g
}

// homesConfiaveis: as UNICAS pastas de onde o agente le log e config do app — a do root e a
// de quem esta no console.
//
// ISTO E FRONTEIRA DE CONFIANCA. O agente roda como root e o log diz a ele quando uma
// sessao abre, quando fecha e quem controla. Antes ele varria /Users/* inteiro e ficava com
// o arquivo de mtime mais novo, seguindo link simbolico e sem olhar o dono: qualquer conta
// local que criasse e ficasse tocando ~/Library/Logs/RustDesk/AcessoFast_rCURRENT.log
// cegava o agente (sem cobranca, sem corte do free, sem girar a senha) ou forjava
// "Connection opened" e "#N peer_id <id>" — sessao falsa, ou auto-adocao da maquina para
// um controlador escolhido. Quem esta no console e quem recebe a sessao; as outras contas
// nao tem nada a dizer ao agente.
//
// Ninguem no console (tela de login): so a do root.
func homesConfiaveis() []string {
	homes := []string{"/var/root"}
	if uid, ok := uidDoConsole(); ok {
		if h, ok := homeDoUid(uid); ok {
			homes = append(homes, h)
		}
	}
	return homes
}

// cacheHome: o findRustdeskLog roda a cada 3s e o nome do usuario so muda quando muda quem
// esta no console. O mutex e porque a matricula (waitForRustDeskID) tambem le a config, e
// nada garante que seja da mesma goroutine.
var cacheHome struct {
	sync.Mutex
	uid  int
	home string
}

// homeDoUid: /Users/<nome> do uid, conferido. A pasta tem que ser diretorio de verdade (nao
// link) e ter o proprio uid como dono: outra conta nao consegue criar pasta com dono
// alheio, entao o que passa aqui e mesmo a casa de quem esta no console. Home fora de
// /Users (rede, por exemplo) fica de fora — como ja ficava com o glob /Users/*.
func homeDoUid(uid int) (string, bool) {
	cacheHome.Lock()
	defer cacheHome.Unlock()
	if cacheHome.home != "" && cacheHome.uid == uid {
		return cacheHome.home, true
	}
	out, err := exec.Command("/usr/bin/id", "-un", strconv.Itoa(uid)).Output()
	if err != nil {
		return "", false
	}
	nome := strings.TrimSpace(string(out))
	if nome == "" || strings.ContainsAny(nome, "/\x00") || nome == "." || nome == ".." {
		return "", false
	}
	home := "/Users/" + nome
	fi, err := os.Lstat(home)
	if err != nil || !fi.IsDir() {
		return "", false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
		return "", false
	}
	cacheHome.uid, cacheHome.home = uid, home
	return home, true
}

// arquivoDoClienteConfiavel: o arquivo (log ou config do app) pode ser lido? Arquivo comum,
// nunca link simbolico, e com dono root ou quem esta no console. Complementa
// homesConfiaveis: mesmo dentro de uma pasta confiavel, um link apontaria para onde quisesse.
func arquivoDoClienteConfiavel(caminho string) (os.FileInfo, bool) {
	fi, err := os.Lstat(caminho)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, false
	}
	if st.Uid == 0 {
		return fi, true
	}
	if uid, ok := uidDoConsole(); ok && int(st.Uid) == uid {
		return fi, true
	}
	return nil, false
}

// findRustDeskExe localiza o executavel do cliente branded dentro do bundle .app.
func findRustDeskExe() (string, error) {
	if fi, err := os.Stat(clientAppExe); err == nil && !fi.IsDir() {
		return clientAppExe, nil
	}
	return "", fmt.Errorf("%s nao encontrado — o cliente AcessoFast nao esta instalado", clientAppExe)
}

// ---------------------------------------------------------------------------
// Identificacao do SO
// ---------------------------------------------------------------------------

func osString() string {
	out, err := exec.Command("sw_vers", "-productVersion").Output()
	if err != nil {
		return "macOS"
	}
	return "macOS " + strings.TrimSpace(string(out))
}

// ---------------------------------------------------------------------------
// Permissao do diretorio de credenciais
// ---------------------------------------------------------------------------

// hardenDir tranca o diretorio para o root apenas.
//
// Mesmo motivo do Windows: /Library/Application Support e legivel por qualquer
// usuario por padrao, e o agent.token e uma CREDENCIAL — quem le o token forja
// eventos de sessao daquela maquina e corrompe o faturamento. Aqui isso e dono root
// (uid 0, gid 0) mais modo 0700, que e o equivalente do icacls com os dois SIDs.
func hardenDir(dir string) error {
	if err := os.Chown(dir, 0, 0); err != nil {
		return fmt.Errorf("chown root em %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod 0700 em %s: %w", dir, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Processo do cliente branded (fontes de verdade FORA do log)
// ---------------------------------------------------------------------------

// clientProcPID devolve o PID do processo do cliente que RECEBE as sessoes.
// (0, false) quando ele nao esta rodando — nesse caso ninguem age.
//
// NAO da pra usar pgrep aqui, e a coleta de campo (01/09) mostrou por que: o cliente
// se divide em dois processos com o MESMO caminho de executavel,
//
//	38229 .../AcessoFast          <- o servidor, e onde esta o socket da sessao
//	38975 .../AcessoFast --cm     <- o gerenciador de conexoes, sem socket nenhum
//
// e o pgrep so devolve PIDs, sem os argumentos que os distinguem. Pegar o errado daria
// "sem socket" com sessao viva, e o agente encerraria a sessao de quem esta
// trabalhando achando que era fantasma. Por isso lemos o ps com os argumentos (e o
// dono, e o horario de inicio) e a escolha vive em escolheServidor (saida_macos.go),
// que tem teste com a saida real.
func clientProcPID() (uint32, bool) {
	p, ok := servidorDoCliente()
	return p.pid, ok
}

// clientProcStartTime devolve o horario de inicio do processo do cliente branded.
// Fonte FORA do log — o log nao distingue restart (conexoes cairam) de rotacao
// benigna (conexoes seguem). (time.Time{}, false) se indisponivel: nesse caso o
// detector nao age. Sai da mesma leitura do ps que escolhe o processo: o horario e
// sempre o do processo escolhido, sem uma segunda chamada em que ele ja pode ser outro.
func clientProcStartTime() (time.Time, bool) {
	p, ok := servidorDoCliente()
	return p.inicio, ok
}

func servidorDoCliente() (procCliente, bool) {
	procs, ok := processosDoApp()
	if !ok {
		return procCliente{}, false
	}
	return escolheServidor(procs, uidConsoleOuNenhum())
}

// processosDoApp le o ps uma vez, com dono e horario de inicio. (nil, false) se o ps falha.
//
// LC_ALL=C NAO e enfeite. O ps responde no idioma da maquina, e o Mac do teste (pt-BR)
// devolveu "qui 20 ago 17:40:23 2026" — dia antes do mes, nomes em portugues. Sem forcar
// o idioma neutro, o parser falharia em toda maquina que nao esteja em ingles, ou seja,
// em praticamente todo cliente nosso. E o agente perderia o sinal de restart do cliente,
// deixando #N preso (fantasma). O lstart sai no fuso local da maquina.
func processosDoApp() ([]procCliente, bool) {
	cmd := exec.Command("ps", "-axo", "pid=,uid=,lstart=,args=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return processosDoCliente(string(out), clientAppExe, time.Local), true
}

// uidConsoleOuNenhum: o uid de quem esta no console, ou -1 (tela de login / sem leitura),
// que e como escolheServidor entende "ninguem".
func uidConsoleOuNenhum() int {
	if uid, ok := uidDoConsole(); ok {
		return uid
	}
	return -1
}

// restartClientService reinicia o cliente branded. Billing B2: e o corte DURO do
// free — derrubar quem segura a conexao derruba a sessao ativa; ao subir, o cliente
// recarrega a config com a senha JA rotacionada.
//
// kickstart -k mata e sobe numa chamada so; o -k existe pra este caso e evita a
// corrida do "stop e depois start", em que o launchd ainda esta desmontando o
// servico quando o start chega.
//
// A ORDEM importa: primeiro o LaunchAgent do usuario, que e quem segura a sessao.
// E ele NAO vive no dominio "system" — o agente roda como root, mas um LaunchAgent
// so existe dentro da sessao grafica, entao o alvo e "gui/<uid>".
func restartClientService() {
	if uid, ok := uidDoConsole(); ok {
		alvo := fmt.Sprintf("gui/%d/%s", uid, clientAgentLabel)
		out, err := exec.Command("launchctl", "kickstart", "-k", alvo).CombinedOutput()
		if err != nil {
			logln("CUT: kickstart %s falhou: %v (%s)", alvo, err, strings.TrimSpace(string(out)))
			recarregaDoPlist(fmt.Sprintf("gui/%d", uid), plistAgentApp)
		} else {
			logln("CUT: %s reiniciado — sessao derrubada, senha nova ativa", alvo)
		}
	} else {
		logln("CUT: ninguem logado na interface grafica — nao ha LaunchAgent do cliente pra reiniciar")
	}

	// O daemon root tambem volta: e ele que atende a tela de login. Pode nem estar
	// instalado (o usuario so ativa o servico se quiser acesso desatendido), entao
	// falhar aqui nao e motivo de alarme — so registra.
	alvoDaemon := "system/" + clientDaemonLabel
	if out, err := exec.Command("launchctl", "kickstart", "-k", alvoDaemon).CombinedOutput(); err != nil {
		logln("CUT: kickstart %s: %v (%s)", alvoDaemon, err, strings.TrimSpace(string(out)))
		recarregaDoPlist("system", plistDaemonApp)
	}
}

// recarregaDoPlist: o kickstart so reinicia servico CARREGADO. Um servico que levou bootout
// (a instalacao do app interrompida entre parar e subir, por exemplo) responde "Could not
// find service" ao kickstart para sempre, e a autocura ficaria tentando de 5 em 5 minutos
// ate alguem reiniciar o Mac. O bootstrap le o plist de novo e poe o servico de volta.
//
// dominio e "system" ou "gui/<uid>"; o do usuario precisa entrar pela sessao dele (asuser).
func recarregaDoPlist(dominio, plist string) {
	var cmd *exec.Cmd
	if dominio == "system" {
		cmd = exec.Command("launchctl", "bootstrap", "system", plist)
	} else {
		uid := strings.TrimPrefix(dominio, "gui/")
		cmd = exec.Command("launchctl", "asuser", uid, "launchctl", "bootstrap", dominio, plist)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		logln("CLIENTE: bootstrap %s %s: %v (%s)", dominio, filepath.Base(plist), err, strings.TrimSpace(string(out)))
		return
	}
	logln("CLIENTE: %s carregado de novo em %s (estava fora do launchd)", filepath.Base(plist), dominio)
}

// uidDoConsole devolve o uid de quem esta na frente da maquina, logado na interface
// grafica. O dono de /dev/console E esse usuario — e a forma classica de descobrir
// isso no macOS, sem depender de nada instalado.
//
// (0, false) quando ninguem esta logado (maquina na tela de login) ou quando a
// leitura falha. Nesse caso nao existe LaunchAgent de usuario para reiniciar, e o
// chamador nao age — mesmo principio do resto do arquivo: quem nao sabe, nao mexe.
//
// Le o dono direto do stat do sistema, sem chamar o comando stat: agora isto roda a cada
// tick (homesConfiaveis, escolheServidor), e um processo a mais a cada 3s nao se paga.
func uidDoConsole() (int, bool) {
	fi, err := os.Stat("/dev/console")
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return 0, false
	}
	return int(st.Uid), true
}

// ---------------------------------------------------------------------------
// Sockets de sessao do cliente branded (equivalente do GetExtendedTcpTable)
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Auto-update: restart do proprio daemon
// ---------------------------------------------------------------------------

// agendaRestart faz o agente voltar a subir ja no binario novo.
//
// No Windows isso exige uma tarefa agendada, porque quem chama o "net stop" morre no
// meio do proprio comando. Aqui o problema e o mesmo — um kickstart no proprio
// servico mataria este processo antes de ele terminar — e a solucao e a mesma ideia:
// o restart sai de um processo DE FORA, que espera e so entao chuta o daemon. O
// launchd sobe de volta sozinho (KeepAlive no .plist).
//
// A espera de 2 minutos e a mesma do Windows, pelo mesmo motivo: o binario ja esta
// trocado no disco, entao nao ha pressa, e um restart imediato cortaria a resposta
// do presence que acabou de chegar.
//
// E O RESTART CONFERE SE O NOVO FICOU DE PE. Um binario que nao roda (arquitetura errada,
// release quebrado) faz o launchd relancar o agente a cada 10s, para sempre, e o .old
// nunca volta sozinho: o Mac fica sem agente ate alguem mexer a mao. Por isso o script,
// depois do kickstart, espera o agente novo gravar marcaAgenteVivo (ele grava depois de
// agenteVivoApos de pe, ver runAgent). Se a marca nao vier em 2 minutos, devolve o .old
// para o lugar, reinicia de novo e anota a versao em updateRecusadoFile, para o agente
// antigo nao tentar a mesma versao outra vez.
//
// Os caminhos e a versao entram como ARGUMENTOS do sh ($1..$6), nunca dentro do texto do
// script: a versao vem do servidor (assinada, mas ainda assim de fora).
const scriptRestart = `sleep 120
rm -f "$3"
launchctl kickstart -k "$5"
i=0
while [ "$i" -lt 120 ]; do
  [ -f "$3" ] && exit 0
  sleep 1
  i=$((i+1))
done
[ -f "$2" ] || exit 0
mv -f "$2" "$1" || exit 1
printf '%s' "$4" > "$6"
launchctl kickstart -k "$5"
`

// marcaAgenteVivo: o agente grava aqui a propria versao depois de agenteVivoApos de pe.
var marcaAgenteVivo = filepath.Join(baseDir, "agente.vivo")

// agenteVivoApos: o launchd relanca um agente que cai a cada ~10s; 30s de pe separa um
// binario que roda de um que morre na subida.
const agenteVivoApos = 30 * time.Second

func agendaRestart() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("os.Executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	cmd := exec.Command("/bin/sh", "-c", scriptRestart, "sh",
		exe, exe+".old", marcaAgenteVivo, updateAplicado, "system/"+agentLaunchdLabel, updateRecusadoFile)
	// Setsid: o filho sobrevive a morte deste processo. Sem isso o kickstart morreria
	// junto com o agente que ele deveria reiniciar.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("agendar kickstart: %w", err)
	}
	// Nao esperamos o filho: ele vive 2 minutos alem daqui. Release evita deixar
	// zumbi caso este processo continue vivo (o caso comum, ate o restart chegar).
	if err := cmd.Process.Release(); err != nil {
		logln("update: nao consegui soltar o processo do restart: %v", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// LaunchDaemon
// ---------------------------------------------------------------------------

// runAgent roda o agente em foreground, que e como o launchd espera: ele NAO deve se
// daemonizar (nada de fork), porque quem supervisiona o processo e o proprio launchd.
// Ao parar o servico, o launchd manda SIGTERM — traduzimos isso no mesmo 'stop' que o
// SCM entrega no Windows, pra que o desligamento passe pelo mesmo caminho de codigo.
func runAgent() {
	stop := make(chan struct{})

	sinais := make(chan os.Signal, 1)
	signal.Notify(sinais, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sinais
		logln("sinal %v recebido — encerrando", s)
		close(stop)
	}()

	// Prova de vida para o restart do auto-update (agendaRestart): so depois de um tempo
	// de pe, que um binario que cai na subida nunca alcanca.
	go func() {
		select {
		case <-time.After(agenteVivoApos):
			_ = os.WriteFile(marcaAgenteVivo, []byte(version), 0o600)
		case <-stop:
		}
	}()

	// Uma instalacao do app interrompida (o agente morreu no meio) deixa o app pela metade.
	recuperaTrocaDoApp()

	worker(stop)
}

// ---------------------------------------------------------------------------
// Aviso na tela de quem esta usando a maquina
// ---------------------------------------------------------------------------

// modeloDialogo: o dialogo do macOS. "giving up after" fecha sozinho no prazo — sem
// isso um aviso que ninguem responde deixaria um osascript vivo para sempre.
const modeloDialogo = `display dialog %s with title %s buttons {"OK"} default button "OK" with icon caution giving up after %d`

// entregaAviso mostra o recado na sessao grafica do usuario. A regra de quando
// mostrar vive em aviso.go; aqui e so a entrega.
//
// O launchctl asuser nao e detalhe: o agente roda como root, FORA de qualquer sessao
// grafica, e um osascript disparado direto dali nao apareceria na tela de ninguem.
// O asuser injeta o comando na sessao do usuario do console — e o equivalente do que
// o WTSSendMessage faz no Windows.
//
// MAS O asuser TROCA A SESSAO, NAO O USUARIO: sozinho, o osascript rodava como ROOT na
// tela de quem esta logado. Por isso o sudo -u, como o sobeCliente ja faz para abrir a
// janela: o dialogo roda com os poderes de quem o ve, e nada alem disso.
func entregaAviso(titulo, mensagem string) {
	uid, ok := uidDoConsole()
	if !ok {
		logln("aviso nao exibido: nenhuma sessao grafica no momento")
		return
	}
	u := strconv.Itoa(uid)
	nome, err := exec.Command("/usr/bin/id", "-un", u).Output()
	if err != nil || strings.TrimSpace(string(nome)) == "" {
		logln("aviso nao exibido: nao achei o nome do usuario %s (%v)", u, err)
		return
	}

	// citaAppleScript NAO e frescura: a mensagem vem do SERVIDOR. Texto com aspas
	// nao escapadas fecharia o literal e o resto viraria CODIGO AppleScript (que pode
	// chamar do shell script). Ver o teste em saida_macos_test.go.
	script := fmt.Sprintf(modeloDialogo,
		citaAppleScript(mensagem), citaAppleScript(titulo), int(avisoTempoTela.Seconds()))

	out, err := exec.Command("launchctl", "asuser", u, "sudo", "-u", strings.TrimSpace(string(nome)),
		"/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		logln("aviso NAO exibido (osascript): %v (%s)", err, strings.TrimSpace(string(out)))
		return
	}
	logln("aviso exibido na tela (uid %d): %s", uid, titulo)
}

// mapaDePais le a lista de processos e devolve filho -> pai. O equivalente do
// snapshot do Windows; a caminhada na arvore e comum aos dois (descendentesDe).
// (nil, false) quando a leitura falha: o chamador nao age nesse caso.
func mapaDePais() (map[uint32]uint32, bool) {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=").Output()
	if err != nil {
		return nil, false
	}
	pais := parseMapaDePais(string(out))
	if len(pais) == 0 {
		// Nem o proprio agente apareceu: a leitura nao vale.
		return nil, false
	}
	return pais, true
}

// socketsDeSessao conta os TCP ESTABLISHED dos PIDs dados que NAO sao o vinculo do
// rendezvous. (0, false) = leitura falhou; o chamador nao age nesse caso.
//
// O lsof aceita varios PIDs numa chamada so (-p com lista separada por virgula), o
// que importa aqui: a partir de 18/09 o watchdog passou a olhar a ARVORE do cliente,
// e nao um processo — uma chamada por PID multiplicaria o custo a cada tick de 3s.
func socketsDeSessao(pids map[uint32]bool) (int, bool) {
	return lsofSockets(pids, portaIgnoradaNaSessao)
}

// socketsDeAcesso: o mesmo, com o filtro de "pode ser acesso remoto" (sessao_socket.go).
func socketsDeAcesso(pids map[uint32]bool) (int, bool) {
	return lsofSockets(pids, portaIgnoradaNoAcesso)
}

// pidsPorNome devolve os PIDs de todos os processos com esse executavel. (nil, false)
// quando o ps falha.
func pidsPorNome(nome string) (map[uint32]bool, bool) {
	out, err := exec.Command("ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, false
	}
	return pidsPorNomeDaSaida(string(out), nome), true
}

func lsofSockets(pids map[uint32]bool, ignorar func(porta uint16) bool) (int, bool) {
	// Nenhum processo = nenhum socket, e isso e uma LEITURA, nao uma falha: e o que o
	// contaSockets do Windows responde. Tratar como falha deixava a atualizacao do app
	// adiada para sempre justo no Mac com o app parado ou quebrado — o que mais precisa
	// da versao nova (acessoEmAndamento dizia "nao consegui ler as conexoes").
	if len(pids) == 0 {
		return 0, true
	}
	lista := make([]string, 0, len(pids))
	for pid := range pids {
		lista = append(lista, strconv.FormatUint(uint64(pid), 10))
	}

	out, err := exec.Command("lsof",
		"-nP", // sem resolver DNS nem nome de porta
		"-a",  // combina os filtros em E, nao em OU
		"-p", strings.Join(lista, ","),
		"-iTCP", "-sTCP:ESTABLISHED",
		"-Fn", // um campo por linha: estavel entre versoes
	).Output()
	if err != nil {
		// O lsof sai com 1 quando NAO ha socket casando o filtro — maquina ociosa,
		// que e caso legitimo e nao falha de leitura. Distinguimos pelo exit code.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 && len(out) == 0 {
			return 0, true
		}
		return 0, false
	}
	return contaSocketsLsof(string(out), ignorar), true
}

// ---------------------------------------------------------------------------
// Logo da empresa (marca.go): pasta que o servico grava e o app le
// ---------------------------------------------------------------------------

// marcaDir fica FORA do baseDir no macOS. O baseDir e 0700 do root (o agent.token mora la)
// e, diferente do Windows, ninguem atravessa um diretorio sem permissao de execucao nele:
// o app, que roda como o usuario logado, nao chegaria na logo. O app (ui/lib/marca.dart, no
// repo do app) le deste MESMO caminho.
var marcaDir = "/Library/Application Support/AcessoFast-marca"

// trancaPastaMarca: dono root, leitura para todos, escrita so do root.
func trancaPastaMarca(dir string) error {
	if err := os.Chown(dir, 0, 0); err != nil {
		return fmt.Errorf("chown root em %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return fmt.Errorf("chmod 0755 em %s: %w", dir, err)
	}
	return nil
}

// appAutoUpdate: o agente do Mac tambem instala o app que o painel mandar. O catalogo
// (client_releases) tem uma linha por plataforma com a MESMA versao, e o servidor so
// oferece a linha 'darwin' para Mac (resolve_client_update).
//
// Isto so presta porque o app e assinado sempre com o MESMO certificado (o nosso, criado em
// 02/12/2026; segredo MACOS_APP_P12). As permissoes de Gravacao de Tela e Acessibilidade
// ficam presas a assinatura: com a assinatura descartavel (ad-hoc) cada versao nova seria um
// app desconhecido para o Mac, e quem acessa veria tela preta ate alguem religar a mao.
const appAutoUpdate = true

// appPacoteSufixo: o release do app no Mac e um .zip com o AcessoFast.app universal
// (Apple Silicon + Intel), feito com ditto (preserva links simbolicos e a assinatura).
const appPacoteSufixo = ".zip"

const (
	appBundle       = "/Applications/AcessoFast.app"
	appBundleAntigo = "/Applications/.AcessoFast-antigo.app" // escondido, so durante a troca
	plistDaemonApp  = "/Library/LaunchDaemons/com.carriez.AcessoFast_service.plist"
	plistAgentApp   = "/Library/LaunchAgents/com.carriez.AcessoFast_server.plist"
)

// requisitoAssinaturaApp: QUEM pode ter assinado o app que o agente poe em /Applications.
//
// O codesign --verify sozinho so prova que a assinatura esta inteira: uma assinatura
// ad-hoc, ou de qualquer certificado, tambem passa. Mas as permissoes de Gravacao de Tela
// e Acessibilidade ficam presas ao certificado. Um app assinado por outro caminho
// instalaria limpo e deixaria a frota com tela preta ate alguem religar a mao em cada Mac.
// Hoje so o CI protegeria disso (build-app-macos.yml), e com a chave Ed25519 vazada nem
// ele. O requisito fixa o identificador do bundle e o certificado raiz: o nosso, criado
// em 02/12/2026 (CN=AcessoFast, SHA-1 2401…81FA, ate 2046; segredo MACOS_APP_P12).
//
// Trocar de certificado exige mudar isto ANTES, num agente que ja esteja na frota. O
// build-app-macos.yml confere o app recem-assinado contra este mesmo texto.
const requisitoAssinaturaApp = `identifier "br.com.acessofast.client" and certificate root = H"240128c022c53b3dd070e06d1b664375d4be81fa"`

const (
	// appSubirTimeout: quanto esperar o processo de fundo (--server) do app novo aparecer.
	appSubirTimeout = 90 * time.Second
	// appDePeApos: o mesmo processo tem que seguir vivo por este tempo depois de visto. Um
	// --server que cai na subida volta pelo launchd a cada segundo, com PID novo, e sem
	// esta espera cada volta pareceria um app de pe.
	appDePeApos = 10 * time.Second
)

// instalaApp troca o AcessoFast.app de /Applications pelo do pacote. Mesmo efeito do
// --silent-install do Windows: para o cliente, troca a pasta, sobe de novo. A config (ID,
// senha) mora em ~/Library/Preferences e nao e tocada.
//
// Antes de mexer em qualquer coisa confere o pacote por dentro: a versao gravada no bundle,
// que o executavel roda NESTE Mac e que a assinatura esta inteira e e a nossa. Confere de
// novo se ninguem abriu acesso, e so entao para os servicos.
//
// O app antigo fica guardado (appBundleAntigo) ate o processo de fundo do novo subir e
// ficar de pe. Nao subiu: o antigo volta. Antes ele era apagado na hora, e a confirmacao
// passava sempre (lia o arquivo de versao do bundle novo e aceitava a janela, que o
// proprio agente reabre): uma versao que caia na subida ficava registrada como instalada,
// o servidor parava de oferecer e o Mac ficava sem acesso, sem volta e sem nova tentativa.
func instalaApp(pacote, versao string) error {
	tmp := filepath.Join(updateDir, "app-"+versao)
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", tmp, err)
	}
	defer os.RemoveAll(tmp)

	if out, err := exec.Command("/usr/bin/ditto", "-x", "-k", pacote, tmp).CombinedOutput(); err != nil {
		return fmt.Errorf("descompactar: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	novo := filepath.Join(tmp, "AcessoFast.app")
	if v := versaoNaPasta(filepath.Join(novo, "Contents", "MacOS")); v != versao {
		return fmt.Errorf("o pacote traz a versao %q, esperava %s", v, versao)
	}
	if err := confereFormatoDoBinario(filepath.Join(novo, "Contents", "MacOS", "AcessoFast")); err != nil {
		return fmt.Errorf("pacote recusado: %w", err)
	}
	// Dono e quarentena AQUI, antes de ir para /Applications: no lugar final um erro deixaria
	// um bundle meio ajustado (e era ignorado). O xattr reclama de arquivo sem o atributo,
	// entao o erro dele nao diz nada.
	if out, err := exec.Command("/usr/sbin/chown", "-R", "root:wheel", novo).CombinedOutput(); err != nil {
		return fmt.Errorf("chown do app novo: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = exec.Command("/usr/bin/xattr", "-dr", "com.apple.quarantine", novo).Run()
	if err := confereAssinaturaDoApp(novo); err != nil {
		return err
	}

	// A ultima palavra sobre acesso em andamento e AQUI, logo antes de parar o app: o
	// download, a descompactacao e o codesign --deep levam seu tempo, e um tecnico que
	// conectou nesse meio-tempo seria derrubado (caso de 06/10).
	if motivo := acessoEmAndamento(); motivo != "" {
		return errAdiado{motivo}
	}

	procsAntes, _ := processosDoApp()
	_, haviaServidor := servidorNovo(procsAntes, uidConsoleOuNenhum(), time.Time{})
	janelaAberta := appJanelaAberta()
	inicio := time.Now()
	paraCliente()

	// Daqui ate a confirmacao, o app antigo fica em appBundleAntigo. Se o agente morrer no
	// meio, recuperaTrocaDoApp (na subida) termina ou desfaz.
	_ = os.RemoveAll(appBundleAntigo)
	if err := os.Rename(appBundle, appBundleAntigo); err != nil {
		sobeCliente(janelaAberta)
		return fmt.Errorf("tirar o app antigo do lugar: %w", err)
	}
	if err := poeNoLugar(novo); err != nil {
		volta := devolveAppAntigo()
		mataRestosDoApp()
		sobeCliente(janelaAberta)
		return fmt.Errorf("colocar o app novo no lugar: %v%s", err, volta)
	}

	// Durante a troca, o launchd relancou do bundle ANTIGO o --server das outras sessoes
	// (tela de login, outro usuario logado): esses so levaram pkill, seguem carregados e tem
	// KeepAlive. Mata de novo: agora o caminho ja e o do app novo, e e dele que eles voltam.
	mataRestosDoApp()
	sobeCliente(janelaAberta)

	if !haviaServidor {
		// Nao havia processo de fundo antes (app parado ou quebrado): nao ha com o que
		// comparar, e o novo e justamente o que pode consertar.
		_ = os.RemoveAll(appBundleAntigo)
		logln("app %s: posto no lugar (nao havia processo de fundo antes para comparar)", versao)
		return nil
	}
	if esperaServidorNovo(inicio, appSubirTimeout) {
		_ = os.RemoveAll(appBundleAntigo)
		return nil
	}

	logln("app %s: o processo de fundo nao ficou de pe em %s — voltando o app anterior", versao, appSubirTimeout)
	paraCliente()
	volta := devolveAppAntigo()
	mataRestosDoApp()
	sobeCliente(janelaAberta)
	return fmt.Errorf("o app novo nao subiu e foi desfeito%s", volta)
}

// confereAssinaturaDoApp: assinatura inteira (todo o bundle, --deep) e assinada por NOS
// (requisitoAssinaturaApp, so no bundle de fora: o que vem dentro tem identificador proprio).
func confereAssinaturaDoApp(bundle string) error {
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", bundle).CombinedOutput(); err != nil {
		return fmt.Errorf("assinatura do bundle nao confere: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "-R", "="+requisitoAssinaturaApp, bundle).CombinedOutput(); err != nil {
		return fmt.Errorf("o bundle nao foi assinado pelo certificado AcessoFast: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// poeNoLugar move o app novo para /Applications. Se o rename falhar (outro volume, o que
// nao deveria acontecer no APFS), copia com ditto, que preserva links e assinatura — no
// destino LIMPO (o ditto mescla com o que encontra) e conferindo a copia, porque copia pela
// metade nao avisa.
func poeNoLugar(novo string) error {
	if err := os.Rename(novo, appBundle); err == nil {
		return nil
	}
	_ = os.RemoveAll(appBundle)
	if out, err := exec.Command("/usr/bin/ditto", novo, appBundle).CombinedOutput(); err != nil {
		return fmt.Errorf("ditto: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if err := confereAssinaturaDoApp(appBundle); err != nil {
		return fmt.Errorf("a copia nao confere: %w", err)
	}
	return nil
}

// devolveAppAntigo poe appBundleAntigo de volta em appBundle. Devolve um texto para juntar
// ao log ou ao erro.
func devolveAppAntigo() string {
	if _, err := os.Lstat(appBundleAntigo); err != nil {
		return " (e nao havia app anterior guardado)"
	}
	_ = os.RemoveAll(appBundle)
	if err := os.Rename(appBundleAntigo, appBundle); err != nil {
		logln("FATAL app: %s ficou sem app e a restauracao falhou (%v); o anterior esta em %s", appBundle, err, appBundleAntigo)
		return fmt.Sprintf(" (E A RESTAURACAO FALHOU: %v)", err)
	}
	return " (o app anterior voltou)"
}

// esperaServidorNovo: um --server que subiu de desde para ca e que segue vivo (mesmo PID,
// mesmo horario de inicio) appDePeApos depois de visto. Procura ate limite; limite zero e
// uma olhada so.
func esperaServidorNovo(desde time.Time, limite time.Duration) bool {
	fim := time.Now().Add(limite)
	for {
		if procs, ok := processosDoApp(); ok {
			if p, ok := servidorNovo(procs, uidConsoleOuNenhum(), desde); ok {
				time.Sleep(appDePeApos)
				if depois, ok := processosDoApp(); ok {
					for _, q := range depois {
						if q.pid == p.pid && q.inicio.Equal(p.inicio) {
							return true
						}
					}
				}
			}
		}
		if !time.Now().Before(fim) {
			return false
		}
		time.Sleep(2 * time.Second)
	}
}

// recuperaTrocaDoApp: na subida do agente, termina ou desfaz uma instalacao do app que
// ficou pela metade (o agente morreu no meio: reboot, kill, queda).
//
//   - so o antigo guardado, nada no lugar: o novo nunca entrou. Volta o antigo.
//   - os dois: o novo entrou e nao chegou a ser confirmado. Para tudo (o que estiver rodando
//     pode ser do bundle antigo), sobe e espera; o novo nao ficou de pe, volta o antigo.
//
// Nos dois casos os servicos podem ter ficado em bootout (o kill caiu entre parar e subir),
// e so o sobeCliente os carrega de novo.
func recuperaTrocaDoApp() {
	if _, err := os.Lstat(appBundleAntigo); err != nil {
		return
	}
	if _, err := os.Lstat(appBundle); err != nil {
		logln("app: instalacao interrompida antes de o app novo entrar —%s", devolveAppAntigo())
		mataRestosDoApp()
		sobeCliente(false)
		return
	}
	logln("app: instalacao interrompida com o app novo no lugar — conferindo se ele fica de pe")
	inicio := time.Now()
	paraCliente()
	sobeCliente(false)
	if esperaServidorNovo(inicio, appSubirTimeout) {
		_ = os.RemoveAll(appBundleAntigo)
		logln("app: o app novo esta de pe; instalacao concluida")
		return
	}
	paraCliente()
	logln("app: o app novo nao ficou de pe —%s", devolveAppAntigo())
	mataRestosDoApp()
	sobeCliente(false)
}

// appJanelaAberta: a janela do app (o executavel sem --server/--cm/--service) esta aberta?
// Se estava, ela volta depois da troca.
func appJanelaAberta() bool {
	out, err := exec.Command("ps", "-axo", "pid=,args=").Output()
	if err != nil {
		return false
	}
	return janelaAbertaNaSaida(string(out), clientAppExe)
}

// paraCliente derruba os dois servicos do cliente e a janela, para o bundle poder ser trocado.
func paraCliente() {
	if uid, ok := uidDoConsole(); ok {
		_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", uid, clientAgentLabel)).Run()
	}
	_ = exec.Command("launchctl", "bootout", "system/"+clientDaemonLabel).Run()
	mataRestosDoApp()
	time.Sleep(time.Second)
}

// mataRestosDoApp: pkill de tudo que roda do app, sem mexer no launchd. O que estiver
// carregado com KeepAlive (o --server das outras sessoes) volta sozinho, do caminho atual.
func mataRestosDoApp() {
	_ = exec.Command("pkill", "-x", "AcessoFast").Run()
	_ = exec.Command("pkill", "-f", "/Applications/AcessoFast.app/Contents/MacOS/service").Run()
	time.Sleep(time.Second)
}

// sobeCliente sobe os servicos de novo (do mesmo jeito que o postinstall do .pkg) e reabre a
// janela se ela estava aberta. Como o USUARIO, nunca como root.
func sobeCliente(reabrirJanela bool) {
	if out, err := exec.Command("launchctl", "bootstrap", "system", plistDaemonApp).CombinedOutput(); err != nil {
		logln("app: bootstrap %s: %v (%s)", clientDaemonLabel, err, strings.TrimSpace(string(out)))
		_ = exec.Command("launchctl", "kickstart", "-k", "system/"+clientDaemonLabel).Run()
	}
	uid, ok := uidDoConsole()
	if !ok {
		return // ninguem logado: o LaunchAgent sobe sozinho no proximo login
	}
	u := strconv.Itoa(uid)
	if out, err := exec.Command("launchctl", "asuser", u, "launchctl", "bootstrap", "gui/"+u, plistAgentApp).CombinedOutput(); err != nil {
		logln("app: bootstrap %s: %v (%s)", clientAgentLabel, err, strings.TrimSpace(string(out)))
		_ = exec.Command("launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/%s", uid, clientAgentLabel)).Run()
	}
	if reabrirJanela {
		if usuario, err := exec.Command("id", "-un", u).Output(); err == nil {
			_ = exec.Command("launchctl", "asuser", u, "sudo", "-u", strings.TrimSpace(string(usuario)),
				"/usr/bin/open", "-a", appBundle).Run()
		}
	}
}
