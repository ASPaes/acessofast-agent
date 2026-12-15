// Testes da interpretacao da saida do macOS. Sem build tag, pelo mesmo motivo do
// saida_macos.go: rodam em qualquer maquina, inclusive no CI do Windows. E o unico
// jeito de o lado Mac ter rede de protecao antes de existir um Mac no processo.
package main

import (
	"fmt"
	"testing"
	"time"
)

// A saida real do lsof -Fn: uma letra por linha. A linha 'p' e o pid, as 'n' sao os
// enderecos. Este caso junta tudo o que uma maquina em atendimento mostra: o vinculo
// ocioso com o rendezvous, o socket do relay e um acesso direto.
func TestContaSocketsSessaoSeparaSessaoDeRendezvous(t *testing.T) {
	saida := "p512\n" +
		"n192.168.0.5:52200->203.0.113.9:21116\n" + // rendezvous: NAO e sessao
		"n192.168.0.5:52201->203.0.113.9:21115\n" + // teste de NAT: NAO e sessao
		"n192.168.0.5:52341->203.0.113.9:21117\n" + // relay: E sessao
		"n192.168.0.5:52999->198.51.100.7:41234\n" // acesso direto: E sessao

	if got := contaSocketsSessao(saida); got != 2 {
		t.Errorf("contaSocketsSessao = %d, esperava 2 (relay + direto)", got)
	}
}

// Maquina ligada e ociosa: so o vinculo com o servidor. Tem que dar ZERO — se desse
// 1, nenhuma sessao fantasma seria detectada, que e o bug que este mecanismo existe
// pra fechar.
func TestContaSocketsSessaoMaquinaOciosaDaZero(t *testing.T) {
	saida := "p512\nn192.168.0.5:52200->203.0.113.9:21116\n"
	if got := contaSocketsSessao(saida); got != 0 {
		t.Errorf("maquina ociosa deu %d socket(s) de sessao, esperava 0", got)
	}
}

// IPv6 vem entre colchetes e cheio de dois-pontos. Ler a porta do primeiro ":" daria
// lixo e a sessao v6 legitima sumiria — falso positivo de fantasma, que ENCERRA a
// sessao de quem esta trabalhando.
func TestContaSocketsSessaoEntendeIPv6(t *testing.T) {
	casos := []struct {
		nome     string
		linha    string
		esperado int
	}{
		{"v6 no relay", "n[2804:14d::1]:52341->[2001:db8::1]:21117", 1},
		{"v6 no rendezvous", "n[2804:14d::1]:52200->[2001:db8::1]:21116", 0},
	}
	for _, c := range casos {
		if got := contaSocketsSessao(c.linha + "\n"); got != c.esperado {
			t.Errorf("%s: contaSocketsSessao = %d, esperava %d", c.nome, got, c.esperado)
		}
	}
}

// Nada que nao seja um socket conectado pode contar como sessao.
func TestContaSocketsSessaoIgnoraOQueNaoEConexao(t *testing.T) {
	casos := []struct {
		nome  string
		saida string
	}{
		{"saida vazia", ""},
		{"so o pid", "p512\n"},
		{"socket em escuta (sem ->)", "p512\nn*:21118\n"},
		{"linha de campo desconhecido", "p512\nX qualquer coisa nova\n"},
		{"porta ilegivel", "p512\nn192.168.0.5:52341->203.0.113.9:abc\n"},
		{"lixo", "p512\nnisto nao e endereco\n"},
	}
	for _, c := range casos {
		if got := contaSocketsSessao(c.saida); got != 0 {
			t.Errorf("%s: contaSocketsSessao = %d, esperava 0", c.nome, got)
		}
	}
}

// O horario de inicio do processo do cliente e o que distingue "o cliente reiniciou e
// derrubou tudo" de "o log so rotacionou". Ler errado aqui encerra sessao viva.
func TestParseLstart(t *testing.T) {
	loc := time.FixedZone("BRT", -3*60*60)

	t.Run("formato do ps", func(t *testing.T) {
		got, ok := parseLstart("Wed Aug 20 08:14:33 2026", loc)
		if !ok {
			t.Fatal("nao interpretou a saida normal do ps")
		}
		want := time.Date(2026, time.August, 20, 8, 14, 33, 0, loc)
		if !got.Equal(want) {
			t.Errorf("parseLstart = %s, esperava %s", got, want)
		}
	})

	// Dia menor que 10 sai com espaco DUPLO ("Aug  5"), que e o formato do ps e nao
	// um erro de copia. Sem normalizar o espaco, todo dia 1 a 9 do mes falharia.
	t.Run("dia de um digito vem com espaco duplo", func(t *testing.T) {
		got, ok := parseLstart("Sat Aug  5 23:04:00 2028", loc)
		if !ok {
			t.Fatal("nao interpretou dia de um digito")
		}
		if got.Day() != 5 || got.Month() != time.August {
			t.Errorf("parseLstart = %s, esperava 5 de agosto", got)
		}
	})

	t.Run("quebra de linha do ps nao atrapalha", func(t *testing.T) {
		if _, ok := parseLstart("Wed Aug 20 08:14:33 2026\n", loc); !ok {
			t.Error("saida com \\n devia ser aceita")
		}
	})

	// Na duvida, false: quem nao sabe nao age.
	t.Run("saida ilegivel devolve false", func(t *testing.T) {
		for _, s := range []string{"", "   ", "sei la", "20/08/2026 08:14:33"} {
			if _, ok := parseLstart(s, loc); ok {
				t.Errorf("parseLstart(%q) devia falhar, mas aceitou", s)
			}
		}
	})
}

// PROVA DE CAMPO (20/08/2026): num MacBook em pt-BR, `ps -o lstart=` respondeu
//
//	qui 20 ago 17:40:23 2026
//
// com nomes em portugues e o dia ANTES do mes. Este teste fixa que o parser rejeita
// isso — de proposito. A solucao nao e ensinar idiomas ao parser (seriam todos os do
// mundo, e o formato tambem muda de ordem); e rodar o ps com LC_ALL=C, o que
// clientProcStartTime faz.
//
// Se alguem um dia remover aquele LC_ALL=C achando que e enfeite, o agente para de
// enxergar o restart do cliente em toda maquina que nao esteja em ingles — ou seja,
// em praticamente todo cliente nosso — e a sessao fica presa como fantasma. Este
// teste e o bilhete explicando isso.
func TestParseLstartRejeitaSaidaLocalizada(t *testing.T) {
	localizadas := []string{
		"qui 20 ago 17:40:23 2026", // pt-BR, visto em campo
		"jue 20 ago 17:40:23 2026", // es
		"gio 20 ago 17:40:23 2026", // it
	}
	for _, s := range localizadas {
		if _, ok := parseLstart(s, time.UTC); ok {
			t.Errorf("parseLstart(%q) aceitou saida localizada — o parser assume LC_ALL=C", s)
		}
	}

	// E a mesma máquina, com LC_ALL=C, responderia assim — que tem que passar.
	if _, ok := parseLstart("Thu Aug 20 17:40:23 2026", time.UTC); !ok {
		t.Error("parseLstart recusou a saida em C locale, que e a que o agente forca")
	}
}

// ---------------------------------------------------------------------------
// DAQUI PRA BAIXO, SAIDA REAL. Coleta de 01/09/2026 num MacBook Pro (macOS 26.5.2,
// arm64) com o cliente branded instalado e uma sessao de verdade aberta a partir do
// Windows. Ate aqui os testes usavam saida que EU inventei; estes usam a que a
// maquina respondeu.
// ---------------------------------------------------------------------------

// linhaPs monta uma linha de `LC_ALL=C ps -axo pid=,uid=,lstart=,args=`. As saidas de campo
// abaixo foram coletadas com `pid=,args=`; o dono e o horario foram acrescentados em
// 03/12/2026, quando a leitura passou a pedir os dois (o resto da linha e o que a maquina
// respondeu).
func linhaPs(pid, uid int, lstart, resto string) string {
	return fmt.Sprintf("%6d %5d %s %s\n", pid, uid, lstart, resto)
}

const lstartPadrao = "Tue Sep  1 09:54:38 2026"

func pidEscolhido(t *testing.T, saida string, uidConsole int) (uint32, bool) {
	t.Helper()
	p, ok := escolheServidor(processosDoCliente(saida, clientAppExeMac, time.UTC), uidConsole)
	return p.pid, ok
}

const clientAppExeMac = "/Applications/AcessoFast.app/Contents/MacOS/AcessoFast"

// O cliente se divide em dois processos e so um segura o socket da sessao. Vigiar o
// errado daria "sem socket" com sessao viva — e o agente encerraria a sessao de quem
// esta trabalhando, achando que era fantasma.
func TestEscolheServidorIgnoraOCm(t *testing.T) {
	const exe = clientAppExeMac
	saida := linhaPs(38229, 501, lstartPadrao, exe) +
		linhaPs(38975, 501, lstartPadrao, exe+" --cm")

	got, ok := pidEscolhido(t, saida, 501)
	if !ok {
		t.Fatal("nao achou o processo do servidor")
	}
	if got != 38229 {
		t.Errorf("escolheServidor = %d, esperava 38229 (o --cm e 38975 e nao vale)", got)
	}
}

func TestEscolheServidorSemCliente(t *testing.T) {
	const exe = clientAppExeMac
	casos := map[string]string{
		"nenhum processo":         "",
		"so o cm":                 linhaPs(38975, 501, lstartPadrao, exe+" --cm"),
		"outro app parecido":      linhaPs(4242, 501, lstartPadrao, "/Applications/RustDesk.app/Contents/MacOS/RustDesk"),
		"linha sem pid valido":    "  abc   501 " + lstartPadrao + " " + exe + "\n",
		"formato antigo, sem uid": "  38229 " + exe + "\n",
		"so o --service":          linhaPs(77, 0, lstartPadrao, exe+" --service"),
	}
	for nome, saida := range casos {
		if _, ok := pidEscolhido(t, saida, 501); ok {
			t.Errorf("%s: devia dar false", nome)
		}
	}
}

// A sessao real foi DIRETA (as duas maquinas na mesma rede), e o unico socket
// ESTABLISHED do cliente era o do peer, numa porta efemera:
//
//	n192.168.35.145:58697->192.168.35.111:55901
//
// Isto derrubou uma suposicao minha: eu esperava ver tambem o vinculo ocioso com o
// rendezvous, como no Windows. No macOS ele nao aparece como TCP ESTABLISHED — a
// maquina ociosa simplesmente nao tem socket nenhum.
//
// A regra continua valendo sem mudanca (ocioso=0, sessao=1), mas por um caminho
// diferente do que eu tinha em mente, e este teste fixa o caso real.
func TestContaSocketsSessaoComSaidaRealDeCampo(t *testing.T) {
	// Exatamente como o lsof -Fn respondeu, com a linha do descritor no meio.
	durante := "p38229\nf50\nn192.168.35.145:58697->192.168.35.111:55901\n"
	if got := contaSocketsSessao(durante); got != 1 {
		t.Errorf("sessao viva deu %d, esperava 1", got)
	}

	// Depois de encerrar, o lsof nao devolveu NADA — nem cabecalho.
	if got := contaSocketsSessao(""); got != 0 {
		t.Errorf("apos encerrar deu %d, esperava 0", got)
	}
}

// O ps daquela maquina, em pt-BR e ja com o LC_ALL=C que o agente forca. Repare no
// dia de um digito ("Sep  1", espaco duplo) e no ENCHIMENTO de espacos no fim — os
// dois vieram assim do sistema, e os dois quebrariam um parser ingenuo.
func TestParseLstartComSaidaRealDeCampo(t *testing.T) {
	got, ok := parseLstart("Tue Sep  1 09:54:38 2026    ", time.UTC)
	if !ok {
		t.Fatal("nao interpretou a saida real do ps com LC_ALL=C")
	}
	want := time.Date(2026, time.September, 1, 9, 54, 38, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("parseLstart = %s, esperava %s", got, want)
	}

	// A mesma maquina, sem LC_ALL=C, respondeu assim — e tem que ser recusado.
	if _, ok := parseLstart("ter  1 set 09:54:38 2026    ", time.UTC); ok {
		t.Error("aceitou a saida em portugues; o agente depende do LC_ALL=C")
	}
}

// A COLETA DE 01/09 COM O .pkg INSTALADO mostrou o que a anterior nao podia mostrar:
// iniciado pelo launchd, o servidor roda com --server. A primeira versao desta regra
// exigia AUSENCIA de argumento e nao o enxergava — o agente dava "servico fora do ar"
// e a autocura reiniciava, de 5 em 5 minutos, um cliente que estava vivo.
func TestEscolheServidorComOClienteInstaladoComoServico(t *testing.T) {
	const exe = clientAppExeMac

	// Saida real da maquina: o servidor na sessao do usuario, e o helper root, que
	// tem outro caminho de executavel e por isso nem entra na conta.
	saida := linhaPs(45382, 501, lstartPadrao, exe+" --server") +
		linhaPs(45384, 0, lstartPadrao, "/Applications/AcessoFast.app/Contents/MacOS/service")
	got, ok := pidEscolhido(t, saida, 501)
	if !ok || got != 45382 {
		t.Errorf("escolheServidor = %d (ok=%v), esperava 45382", got, ok)
	}

	// Com os dois presentes, o --server vence o sem-argumento: quando ele existe, e
	// ele quem segura a sessao.
	ambos := linhaPs(100, 501, lstartPadrao, exe) + linhaPs(200, 501, lstartPadrao, exe+" --server") +
		linhaPs(300, 501, lstartPadrao, exe+" --cm")
	got, ok = pidEscolhido(t, ambos, 501)
	if !ok || got != 200 {
		t.Errorf("escolheServidor = %d (ok=%v), esperava 200 (--server)", got, ok)
	}
}

// Mais de um --server ao mesmo tempo: troca rapida de usuario, ou a passagem da tela de
// login para a sessao. A escolha antiga ficava com o ULTIMO da lista; o watchdog podia
// contar os sockets do usuario errado e encerrar como fantasma a sessao viva do outro.
func TestEscolheServidorPrefereQuemEstaNoConsole(t *testing.T) {
	const exe = clientAppExeMac
	saida := linhaPs(500, 0, "Tue Sep  1 08:00:00 2026", exe+" --server") + // tela de login
		linhaPs(600, 501, "Tue Sep  1 09:00:00 2026", exe+" --server") + // quem esta no console
		linhaPs(700, 502, "Tue Sep  1 10:00:00 2026", exe+" --server") // outro usuario, mais novo

	if got, _ := pidEscolhido(t, saida, 501); got != 600 {
		t.Errorf("com o 501 no console escolheu %d, esperava 600", got)
	}
	if got, _ := pidEscolhido(t, saida, 502); got != 700 {
		t.Errorf("com o 502 no console escolheu %d, esperava 700", got)
	}
	if got, _ := pidEscolhido(t, saida, -1); got != 500 {
		t.Errorf("na tela de login escolheu %d, esperava 500 (o do root)", got)
	}
	// Quem esta no console nao tem --server (ainda subindo): fica o mais novo dos outros.
	if got, _ := pidEscolhido(t, saida, 503); got != 700 {
		t.Errorf("sem --server do console escolheu %d, esperava 700 (o mais novo)", got)
	}
}

// O horario sai da mesma linha que escolhe o processo, e o lstart com dia de um digito
// tem espaco duplo. Linha com lstart em portugues (sem o LC_ALL=C) nao conta.
func TestProcessosDoClienteLeDonoEHorario(t *testing.T) {
	const exe = clientAppExeMac
	saida := linhaPs(45382, 501, "Tue Sep  1 09:54:38 2026", exe+" --server") +
		"  45383   501 ter  1 set 09:54:38 2026 " + exe + " --server\n"
	procs := processosDoCliente(saida, exe, time.UTC)
	if len(procs) != 1 {
		t.Fatalf("leu %d processos, esperava 1 (a linha em portugues fica de fora)", len(procs))
	}
	p := procs[0]
	if p.pid != 45382 || p.uid != 501 || !temArgumento(p.args, "--server") {
		t.Errorf("leu %+v", p)
	}
	if want := time.Date(2026, time.September, 1, 9, 54, 38, 0, time.UTC); !p.inicio.Equal(want) {
		t.Errorf("inicio = %s, esperava %s", p.inicio, want)
	}
}

// A confirmacao da instalacao do app: so vale um --server que subiu DEPOIS da troca. O
// antigo nao prova nada, e a janela tambem nao (quem a reabre e o proprio agente).
func TestServidorNovoSoContaOQueSubiuDepois(t *testing.T) {
	const exe = clientAppExeMac
	troca := time.Date(2026, time.December, 3, 10, 0, 0, 500e6, time.UTC)
	antigo := linhaPs(100, 501, "Thu Dec  3 09:59:59 2026", exe+" --server")
	janela := linhaPs(200, 501, "Thu Dec  3 10:00:05 2026", exe)
	mesmoSegundo := linhaPs(300, 501, "Thu Dec  3 10:00:00 2026", exe+" --server")

	if _, ok := servidorNovo(processosDoCliente(antigo+janela, exe, time.UTC), 501, troca); ok {
		t.Error("aceitou o --server de antes da troca, ou a janela")
	}
	p, ok := servidorNovo(processosDoCliente(antigo+janela+mesmoSegundo, exe, time.UTC), 501, troca)
	if !ok || p.pid != 300 {
		t.Errorf("servidorNovo = %d (ok=%v), esperava 300 (subiu no segundo da troca)", p.pid, ok)
	}
}

// A caminhada na arvore (descendentesDe) ja tem teste no lado comum; aqui e o parse
// da saida do ps, que e por onde o mapa chega no macOS.
func TestParseMapaDePais(t *testing.T) {
	// Formato de `ps -axo pid=,ppid=`: colunas alinhadas a direita, com folga.
	saida := "    1     0\n  501     1\n 45382   501\n 45384 45382\n"

	pais := parseMapaDePais(saida)
	if len(pais) != 4 {
		t.Fatalf("esperava 4 processos, veio %d: %v", len(pais), pais)
	}
	if pais[45384] != 45382 {
		t.Errorf("pai de 45384 = %d, esperava 45382", pais[45384])
	}

	// Com esse mapa, a arvore do cliente (raiz 45382) tem que pegar o filho.
	arvore := descendentesDe(pais, 45382)
	if !arvore[45382] || !arvore[45384] {
		t.Errorf("arvore de 45382 incompleta: %v", arvore)
	}
	if arvore[501] {
		t.Error("a arvore subiu para o pai; descendentesDe deve so descer")
	}
}

func TestParseMapaDePaisIgnoraLixo(t *testing.T) {
	saida := "PID PPID\n" + // cabecalho, se alguem tirar o "=" do formato
		"   abc   1\n" + // pid ilegivel
		"   0      1\n" + // pid 0 nao existe
		"   700\n" + // linha incompleta
		"\n" +
		"   800   700\n"
	pais := parseMapaDePais(saida)
	if len(pais) != 1 || pais[800] != 700 {
		t.Errorf("esperava so 800->700, veio %v", pais)
	}
}

// FRONTEIRA DE CONFIANCA, nao formatacao. A mensagem do aviso vem do SERVIDOR e
// termina dentro de um script AppleScript; o launchctl asuser so troca a sessao, o
// processo continua ROOT. Aspa que fecha o literal deixa o resto ser executado — e o
// AppleScript chama shell (`do shell script`).
func TestCitaAppleScriptNaoDeixaEscaparDoLiteral(t *testing.T) {
	casos := []struct {
		nome     string
		entrada  string
		esperado string
	}{
		{"texto simples", "Atualize o AcessoFast", `"Atualize o AcessoFast"`},
		{"com aspas", `diga "ola"`, `"diga \"ola\""`},
		// Barra invertida sem dobrar nao e so cosmetica: no AppleScript "C:\temp" vira
		// C:<tab>emp, e uma barra antes de aspa ESCAPA a escapada (ver o caso abaixo).
		{"com barra invertida", `C:\temp`, `"C:` + barras2 + `temp"`},
		{"quebra de linha", "linha1\nlinha2", `"linha1\nlinha2"`},
		{"crlf", "a\r\nb", `"a\nb"`},
		{
			// A tentativa de injecao: fechar o literal e emendar codigo.
			"injecao de AppleScript",
			`x" & (do shell script "id") & "`,
			`"x\" & (do shell script \"id\") & \""`,
		},
		{
			// A injecao que passava: a barra do atacante + a barra da escapada viram
			// uma barra literal, a aspa fecha o literal, o comando nao usa aspas
			// (character id) e o "--" comenta o resto da linha, inclusive a aspa final.
			"injecao com barra antes da aspa",
			`\" & (do shell script (character id {105, 100})) --`,
			`"\\\" & (do shell script (character id {105, 100})) --"`,
		},
	}
	for _, c := range casos {
		got := citaAppleScript(c.entrada)
		if got != c.esperado {
			t.Errorf("%s:\n  citaAppleScript(%q)\n  =      %s\n  espera %s", c.nome, c.entrada, got, c.esperado)
		}
		if fim := fimDoLiteralAppleScript(got); fim != len(got)-1 {
			t.Errorf("%s: o literal %s termina na posicao %d, nao no fim (%d): o resto viraria codigo", c.nome, got, fim, len(got)-1)
		}
	}

	// Invariante que resume tudo: qualquer mistura de aspas, barras e quebras de linha
	// tem que dar UM literal que so termina na ultima aspa. Checar so "toda aspa tem
	// barra antes" nao basta: em \\" a barra antes da aspa e ela mesma escapada.
	pedacos := []string{`"`, `\`, "\n", "\r", "a", ` `, `--`}
	var gera func(prefixo string, n int)
	gera = func(prefixo string, n int) {
		if n == 0 {
			saida := citaAppleScript(prefixo)
			if fim := fimDoLiteralAppleScript(saida); fim != len(saida)-1 {
				t.Fatalf("citaAppleScript(%q) = %s escapa do literal na posicao %d", prefixo, saida, fim)
			}
			return
		}
		for _, p := range pedacos {
			gera(prefixo+p, n-1)
		}
	}
	gera("", 5)
}

// barra e barras2 por codigo, nao por literal: '\\' e `\\` sao justamente o que se
// erra (ou se perde copiando) sem perceber — foi assim que citaAppleScript deixou de
// dobrar a barra.
const (
	barra   = byte(0x5c)
	barras2 = string(barra) + string(barra)
)

// fimDoLiteralAppleScript le s como o AppleScript le um literal de texto: abre na aspa
// da posicao 0, barra invertida consome o caractere seguinte, a primeira aspa sem
// escape fecha. Devolve a posicao dessa aspa (-1 se nao abre ou nao fecha).
func fimDoLiteralAppleScript(s string) int {
	if len(s) == 0 || s[0] != '"' {
		return -1
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case barra:
			i++
		case '"':
			return i
		}
	}
	return -1
}

// A atualizacao do app so pode rodar sem acesso aberto em NENHUM sentido. A janela do app
// logado fala com o painel por HTTPS: isso nao e acesso e nao pode segurar a atualizacao.
func TestContaSocketsLsofNoAcessoIgnoraWeb(t *testing.T) {
	saida := "p700\n" +
		"n192.168.0.5:52200->203.0.113.9:21116\n" + // rendezvous
		"n192.168.0.5:52300->104.18.1.1:443\n" + // painel (HTTPS)
		"n192.168.0.5:52301->140.82.112.3:80\n" // http
	if got := contaSocketsLsof(saida, portaIgnoradaNoAcesso); got != 0 {
		t.Errorf("sem acesso: contaSocketsLsof = %d, esperava 0", got)
	}
	saida += "n192.168.0.5:52341->203.0.113.9:21117\n" // relay: acesso aberto
	if got := contaSocketsLsof(saida, portaIgnoradaNoAcesso); got != 1 {
		t.Errorf("com acesso pelo relay: contaSocketsLsof = %d, esperava 1", got)
	}
	// O watchdog de sessao NAO ignora 443 (porta efemera de peer pode cair em qualquer
	// numero, e a regra dele so tira o rendezvous).
	if got := contaSocketsSessao(saida); got != 3 {
		t.Errorf("contaSocketsSessao = %d, esperava 3", got)
	}
}

// ps -axo pid=,comm= no macOS: o comm vem com o caminho inteiro do executavel, com espaco
// no meio quando o caminho tem espaco.
func TestPidsPorNomeDaSaida(t *testing.T) {
	saida := "  1 /sbin/launchd\n" +
		"  512 /Applications/AcessoFast.app/Contents/MacOS/AcessoFast\n" +
		"  513 /Applications/AcessoFast.app/Contents/MacOS/service\n" +
		" 9001 /Library/Application Support/AcessoFast/acessofast-agent\n" +
		"  777 /Applications/AcessoFast.app/Contents/MacOS/AcessoFast\n" +
		"lixo\n"
	got := pidsPorNomeDaSaida(saida, "AcessoFast")
	if len(got) != 2 || !got[512] || !got[777] {
		t.Errorf("pidsPorNomeDaSaida = %v, esperava {512, 777}", got)
	}
	if got := pidsPorNomeDaSaida(saida, "acessofast-agent"); len(got) != 1 || !got[9001] {
		t.Errorf("caminho com espaco: %v, esperava {9001}", got)
	}
}

// A janela do app volta depois da atualizacao so se estava aberta. Os processos de fundo
// (--server, --cm, --tray) nao contam: voltam sozinhos pelo launchd.
func TestJanelaAbertaNaSaida(t *testing.T) {
	exe := "/Applications/AcessoFast.app/Contents/MacOS/AcessoFast"
	fundo := "  10 " + exe + " --server\n" +
		"  11 " + exe + " --cm\n" +
		"  12 /Applications/AcessoFast.app/Contents/MacOS/service\n"
	if janelaAbertaNaSaida(fundo, exe) {
		t.Error("so processos de fundo: a janela nao devia contar como aberta")
	}
	if !janelaAbertaNaSaida(fundo+"  13 "+exe+"\n", exe) {
		t.Error("o executavel sem argumento e a janela aberta")
	}
	if !janelaAbertaNaSaida(fundo+"  14 "+exe+" -psn_0_12345\n", exe) {
		t.Error("aberto pelo Finder (-psn_...) tambem e a janela")
	}
}
