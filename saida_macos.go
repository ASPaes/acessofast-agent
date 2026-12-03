// AcessoFast — agente: interpretacao da saida dos comandos do macOS.
//
// POR QUE ESTE ARQUIVO NAO TEM `//go:build darwin`, sendo que so o macOS usa isto:
//
// Aqui mora a parte do lado Mac que pode errar EM SILENCIO. Contar um socket a mais
// e a sessao nunca termina (fantasma, "em atendimento" pra sempre); contar um a menos
// e a sessao de quem esta trabalhando e cortada no meio. Nenhum dos dois da erro,
// nenhum aparece em log — os dois so aparecem na fatura do cliente.
//
// Se estivesse sob build tag, este codigo so poderia ser testado numa maquina Apple,
// que e exatamente a maquina que nao temos a mao. Sem tag, ele compila e e testado
// em qualquer lugar — inclusive no CI do Windows e na maquina de quem programa.
//
// Sao funcoes PURAS: recebem texto, devolvem valor. Nao chamam comando nenhum, nao
// tocam disco nem rede. Quem executa lsof e ps e o plat_darwin.go; aqui so
// interpretamos o que eles disseram. No binario Windows isso custa algumas centenas
// de bytes e nao roda nunca.
package main

import (
	"strconv"
	"strings"
	"time"
)

// contaSocketsSessao interpreta a saida de
//
//	lsof -nP -a -p <pid> -iTCP -sTCP:ESTABLISHED -Fn
//
// e devolve quantos sockets sao de SESSAO — isto e, todos menos o vinculo que a
// maquina ociosa mantem com o rendezvous (portas portaNatTest e portaRendezvous).
//
// O formato -F e "um campo por linha, prefixado pela letra do campo". So as linhas
// que comecam com 'n' carregam endereco; as outras ('p' de pid, e o que mais vier em
// versoes futuras) sao ignoradas de proposito, e nao por descuido: ignorar o
// desconhecido e o que faz este parser sobreviver a uma atualizacao do macOS.
//
// Uma linha de socket conectado tem a forma
//
//	n192.168.0.5:52341->203.0.113.9:21117
//
// e em IPv6 os enderecos vem entre colchetes:
//
//	n[2804:14d::1]:52341->[2001:db8::1]:21117
//
// Por isso a porta remota sai do ULTIMO ":" depois da seta, e nao do primeiro: num
// endereco v6 os dois-pontos aparecem varias vezes, e pegar o primeiro leria lixo.
func contaSocketsSessao(saidaLsof string) int {
	return contaSocketsLsof(saidaLsof, portaIgnoradaNaSessao)
}

// contaSocketsLsof e a mesma leitura com o filtro de porta escolhido pelo chamador:
// portaIgnoradaNaSessao (watchdog de sessao) ou portaIgnoradaNoAcesso (atualizacao do app).
func contaSocketsLsof(saidaLsof string, ignorar func(porta uint16) bool) int {
	total := 0
	for _, linha := range strings.Split(saidaLsof, "\n") {
		linha = strings.TrimSpace(linha)
		if !strings.HasPrefix(linha, "n") {
			continue
		}
		seta := strings.Index(linha, "->")
		if seta < 0 {
			continue // sem par remoto: e socket em escuta, nao sessao
		}
		remoto := linha[seta+2:]
		i := strings.LastIndex(remoto, ":")
		if i < 0 {
			continue
		}
		porta, err := strconv.Atoi(strings.TrimSpace(remoto[i+1:]))
		if err != nil || porta <= 0 || porta > 65535 {
			continue
		}
		if ignorar(uint16(porta)) {
			continue // maquina ociosa falando com o servidor (ou web, no caso do acesso)
		}
		total++
	}
	return total
}

// parseLstart interpreta a saida de `ps -o lstart= -p <pid>`, que sai no formato
//
//	Wed Aug 20 08:14:33 2026
//
// sem fuso nenhum — o horario e o LOCAL da maquina, por isso a localizacao entra por
// parametro (o chamador passa time.Local; o teste passa uma fixa, senao o resultado
// mudaria conforme o fuso de quem roda o teste).
//
// (zero, false) quando nao da pra ler. O chamador trata isso como "nao sei", e
// quem nao sabe nao age: um horario errado aqui faria o agente concluir que o
// cliente reiniciou e encerrar uma sessao que esta viva.
func parseLstart(saida string, loc *time.Location) (time.Time, bool) {
	s := strings.Join(strings.Fields(saida), " ") // normaliza o espaco duplo do dia < 10
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", s, loc)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// procCliente: uma linha de `ps -axo pid=,uid=,lstart=,args=` que e do executavel do app.
type procCliente struct {
	pid    uint32
	uid    int
	inicio time.Time
	args   []string
}

// processosDoCliente interpreta a saida de
//
//	LC_ALL=C ps -axo pid=,uid=,lstart=,args=
//
// e devolve as linhas do executavel exe. O lstart ocupa SEMPRE cinco campos com LC_ALL=C
// ("Wed Aug 20 08:14:33 2026"; o espaco duplo do dia < 10 some no Fields), entao o
// executavel e o oitavo campo. Linha que nao fecha nesse formato fica de fora: quem nao
// sabe ler, nao conta.
func processosDoCliente(saidaPs, exe string, loc *time.Location) []procCliente {
	var procs []procCliente
	for _, linha := range strings.Split(saidaPs, "\n") {
		campos := strings.Fields(linha)
		if len(campos) < 8 || campos[7] != exe {
			continue
		}
		pid, err := strconv.ParseUint(campos[0], 10, 32)
		if err != nil || pid == 0 {
			continue
		}
		uid, err := strconv.Atoi(campos[1])
		if err != nil || uid < 0 {
			continue
		}
		inicio, ok := parseLstart(strings.Join(campos[2:7], " "), loc)
		if !ok {
			continue
		}
		procs = append(procs, procCliente{pid: uint32(pid), uid: uid, inicio: inicio, args: campos[8:]})
	}
	return procs
}

// escolheServidor acha, entre os processos do app, o que RECEBE as sessoes — e so ele.
//
// PROVA DE CAMPO (01/09/2026, sessao viva): o cliente se divide em dois processos,
//
//	38229 /Applications/AcessoFast.app/Contents/MacOS/AcessoFast
//	38975 /Applications/AcessoFast.app/Contents/MacOS/AcessoFast --cm
//
// e o socket da sessao estava SO no primeiro; o --cm (gerenciador de conexoes, a
// janelinha que mostra quem esta conectado) nao tinha socket nenhum. Vigiar o
// processo errado daria "sem socket" com sessao viva — e o agente encerraria a
// sessao de quem esta trabalhando, achando que era fantasma.
//
// O ARGUMENTO DEPENDE DE COMO O CLIENTE FOI INICIADO:
//
//	instalado como servico   AcessoFast --server     <- launchd, o caso do cliente
//	aberto a mao pela pessoa AcessoFast              <- sem argumento
//
// Por isso a regra e por EXCLUSAO (o --cm nunca serve) e por PREFERENCIA, nesta ordem:
//
//  1. o --server de quem esta no console (uidConsole);
//  2. sem ninguem no console (uidConsole < 0, tela de login), o --server do root;
//  3. qualquer outro --server — troca rapida de usuario, ou a passagem da tela de login
//     para a sessao, quando os dois existem por alguns segundos;
//  4. a janela aberta a mao, sem argumento.
//
// Empate fica com o mais NOVO. Antes desta ordem a escolha era o ultimo --server da
// lista, ou seja, arbitraria: com dois usuarios logados o watchdog podia contar os
// sockets do usuario errado e, cinco minutos depois, encerrar como fantasma a sessao
// viva do outro (e girar a senha).
func escolheServidor(procs []procCliente, uidConsole int) (procCliente, bool) {
	var melhor procCliente
	melhorNota := 0
	for _, p := range procs {
		if temArgumento(p.args, "--cm") {
			continue
		}
		nota := 0
		switch {
		case temArgumento(p.args, "--server") && uidConsole >= 0 && p.uid == uidConsole:
			nota = 4
		case temArgumento(p.args, "--server") && uidConsole < 0 && p.uid == 0:
			nota = 3
		case temArgumento(p.args, "--server"):
			nota = 2
		case len(p.args) == 0:
			nota = 1
		default:
			continue // --service, --tray e o que vier: nao recebem sessao
		}
		if nota > melhorNota || (nota == melhorNota && p.inicio.After(melhor.inicio)) {
			melhor, melhorNota = p, nota
		}
	}
	return melhor, melhorNota > 0
}

// servidorNovo: o --server (so ele, nunca a janela) que subiu de desde para ca, na mesma
// ordem de preferencia de escolheServidor. E a prova de que o app recem-instalado ficou de
// pe: a janela nao serve, porque quem a reabre e o proprio agente.
//
// O lstart tem resolucao de segundo, entao desde e truncado: um processo que subiu no
// mesmo segundo da troca conta como novo.
func servidorNovo(procs []procCliente, uidConsole int, desde time.Time) (procCliente, bool) {
	desde = desde.Truncate(time.Second)
	var servidores []procCliente
	for _, p := range procs {
		if temArgumento(p.args, "--server") && !p.inicio.Before(desde) {
			servidores = append(servidores, p)
		}
	}
	return escolheServidor(servidores, uidConsole)
}

func temArgumento(argumentos []string, alvo string) bool {
	for _, a := range argumentos {
		if a == alvo {
			return true
		}
	}
	return false
}

// parseMapaDePais interpreta a saida de `ps -axo pid=,ppid=` e devolve filho -> pai,
// que e o que descendentesDe (sessao_socket.go) precisa pra caminhar a arvore.
//
// Existe pelo mesmo motivo do resto deste arquivo: a REGRA de caminhada ja tem teste
// no lado comum, e o parse — onde da pra errar em silencio — passa a ter tambem.
func parseMapaDePais(saidaPs string) map[uint32]uint32 {
	pais := make(map[uint32]uint32, 256)
	for _, linha := range strings.Split(saidaPs, "\n") {
		campos := strings.Fields(linha)
		if len(campos) < 2 {
			continue
		}
		pid, err1 := strconv.ParseUint(campos[0], 10, 32)
		ppid, err2 := strconv.ParseUint(campos[1], 10, 32)
		if err1 != nil || err2 != nil || pid == 0 {
			continue
		}
		pais[uint32(pid)] = uint32(ppid)
	}
	return pais
}

// citaAppleScript transforma um texto em literal de string do AppleScript.
//
// ISTO E FRONTEIRA DE CONFIANCA, nao formatacao. A mensagem do aviso vem do
// SERVIDOR e vai para dentro de um script na sessao do usuario logado. Texto com aspas
// nao escapadas FECHARIA o literal, e o que viesse depois seria executado como codigo —
// e o macOS deixa o AppleScript chamar `do shell script`. Ate 03/12/2026 o script rodava
// como ROOT (o launchctl asuser troca a sessao, nao o usuario); hoje roda como o usuario
// (sudo -u, em entregaAviso), mas o escape continua sendo a fronteira.
//
// A ordem importa: a barra invertida primeiro (dobrada), senao a escapada da aspa
// seria escapada de novo e o literal quebraria de outro jeito. Sem dobrar, uma barra
// do texto antes de uma aspa escapa a barra da escapada, e a aspa fecha o literal:
// `\" & (do shell script (character id {105, 100})) --` rodava o comando (o teste
// tem o caso). A barra vai em hexadecimal (0x5c) de proposito: escrita como literal,
// a dobrada ja se perdeu uma vez sem ninguem ver. Quebra de linha vira a sequencia
// \n, porque literal do AppleScript nao aceita linha crua no meio.
func citaAppleScript(s string) string {
	s = strings.ReplaceAll(s, "\x5c", "\x5c\x5c")
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r\n", `\n`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\n`)
	return `"` + s + `"`
}

// pidsPorNomeDaSaida interpreta a saida de `ps -axo pid=,comm=` e devolve os PIDs cujo
// executavel tem esse nome (comparando o ultimo componente do caminho). Sem build tag para
// ter teste em qualquer maquina, como o resto deste arquivo.
func pidsPorNomeDaSaida(saidaPs, nome string) map[uint32]bool {
	pids := map[uint32]bool{}
	for _, linha := range strings.Split(saidaPs, "\n") {
		linha = strings.TrimSpace(linha)
		if linha == "" {
			continue
		}
		campos := strings.SplitN(linha, " ", 2)
		if len(campos) != 2 {
			continue
		}
		pid, err := strconv.ParseUint(strings.TrimSpace(campos[0]), 10, 32)
		if err != nil {
			continue
		}
		cmd := strings.TrimSpace(campos[1])
		if i := strings.LastIndex(cmd, "/"); i >= 0 {
			cmd = cmd[i+1:]
		}
		if strings.EqualFold(cmd, nome) {
			pids[uint32(pid)] = true
		}
	}
	return pids
}

// janelaAbertaNaSaida diz, pela saida de `ps -axo pid=,args=`, se a JANELA do app esta aberta:
// o executavel do app sem nenhum dos argumentos dos processos de fundo (--server, --cm,
// --service, --tray). Os de fundo voltam sozinhos pelo launchd; a janela, so se alguem abrir.
func janelaAbertaNaSaida(saidaPs, exe string) bool {
	for _, linha := range strings.Split(saidaPs, "\n") {
		linha = strings.TrimSpace(linha)
		i := strings.Index(linha, exe)
		if i < 0 {
			continue
		}
		resto := strings.TrimSpace(linha[i+len(exe):])
		if resto == "" || !strings.HasPrefix(resto, "--") {
			return true
		}
	}
	return false
}
