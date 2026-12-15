// AcessoFast — atualiza_app.go — ATUALIZACAO DO APP (AcessoFast.exe) PELO AGENTE.
//
// O app AcessoFast (o cliente, rebrand do RustDesk) nunca se atualizou sozinho: o aviso de
// versao nova do RustDesk foi desligado e nada entrou no lugar. Este arquivo poe o agente,
// que ja roda como SYSTEM e ja sabe trocar o proprio binario (update.go), para instalar a
// versao do app que o painel mandar.
//
// O canal e o mesmo do auto-update do agente:
//   - todo presence leva client_version (o que esta instalado);
//   - o servidor resolve o alvo (device -> tenant -> global, tabela client_releases) e, se
//     for diferente, devolve client_update {version, url, sha256, signature};
//   - o agente confere a assinatura ANTES de baixar, confere o sha256 depois, e so instala
//     com a maquina ociosa.
//
// A assinatura usa a MESMA chave do agente mas outro prefixo ("acessofast-client:v1:"): uma
// assinatura de release do agente nao vale como release do app, e vice-versa.
//
// Instalar e por plataforma (instalaApp): no Windows, rodar o executavel unico do app com
// --silent-install, como o instalador de producao faz; no Mac, trocar o AcessoFast.app de
// /Applications pelo do .zip (plat_darwin.go). Por cima do AcessoFast instalado, o RustDesk para o servico, troca a pasta
// de Program Files e sobe o servico de novo; a config (ID, senha) mora em outra pasta e nao
// e tocada. Testado em 01/10/2026 no PC do Ryan: ID 307871329 antes e depois, servico de
// volta em 10s, agente seguiu matriculado.
//
// Versao do app: arquivo acessofast-versao.txt na pasta do app (o build do app novo grava,
// ex.: 2026.10.01-875ebe8). O AcessoFast antigo nao tem o arquivo e e reportado como
// "legado" — e esse o publico da primeira troca.
package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	appVersaoArquivo = "acessofast-versao.txt"
	appVersaoLegado  = "legado"
	// Quanto esperar o app novo ficar de pe (servico rodando E arquivo de versao novo). No
	// teste real foram 10s; o teto cobre maquina lenta sem prender o worker para sempre.
	appInstalaTimeout = 3 * time.Minute
)

// Estado por execucao, como o do update do agente (update.go): so a goroutine do worker
// toca, entao sem mutex.
var (
	appUpdateTries    = map[string]int{}
	appUpdateAplicado string
	// Bloco client_update do ultimo presence. O postEventFull guarda e o worker aplica
	// depois do update do agente, no mesmo tick (maquina ociosa).
	appUpdatePendente *updateInfo
)

// versaoDoApp devolve a versao do app instalado: o conteudo de acessofast-versao.txt, ou
// "legado" para o AcessoFast antigo (sem o arquivo). Vazio = app nao encontrado — nesse
// caso o agente nao reporta nada e o servidor nao oferece atualizacao.
func versaoDoApp() string {
	exe, err := findRustDeskExe()
	if err != nil {
		return ""
	}
	return versaoNaPasta(filepath.Dir(exe))
}

func versaoNaPasta(pasta string) string {
	b, err := os.ReadFile(filepath.Join(pasta, appVersaoArquivo))
	if err != nil {
		return appVersaoLegado
	}
	v := strings.TrimSpace(string(b))
	// Rotulo de build, nao texto livre: algo estranho no arquivo nao vira versao.
	if v == "" || len(v) > 40 || strings.ContainsAny(v, " \t\r\n") {
		return appVersaoLegado
	}
	return v
}

// manifestoCanonicoApp e EXATAMENTE a string que o CI assina para um release do app.
func manifestoCanonicoApp(version, sha256hex string) string {
	return "acessofast-client:v1:" + version + ":" + strings.ToLower(sha256hex)
}

// motivoPularApp decide se o bloco deve ser IGNORADO; "" = pode aplicar. Pura, como a
// motivoPular do agente, para ser testada sozinha.
func motivoPularApp(u *updateInfo, atual, jaAplicado string, tentativas int) string {
	switch {
	case u == nil || u.Version == "" || u.URL == "" || u.SHA256 == "" || u.Signature == "":
		return "manifesto incompleto"
	case atual == "":
		return "app nao encontrado nesta maquina"
	case u.Version == atual:
		return "ja estamos nesta versao"
	case u.Version == jaAplicado:
		return "ja instalada nesta execucao"
	case tentativas >= updateMaxTries:
		return "falhou demais nesta execucao"
	}
	return ""
}

// acessoEmAndamento devolve "" quando nenhum AcessoFast desta maquina tem acesso remoto aberto
// (recebido ou feito daqui), ou o motivo para esperar.
func acessoEmAndamento() string {
	pids := map[uint32]bool{}
	if p, ok := pidsDoCliente(); ok {
		for pid := range p {
			pids[pid] = true
		}
	}
	nome := "AcessoFast.exe"
	if exe, err := findRustDeskExe(); err == nil {
		nome = filepath.Base(exe)
	}
	p, ok := pidsPorNome(nome)
	if !ok {
		return "nao consegui listar os processos"
	}
	for pid := range p {
		pids[pid] = true
	}
	n, ok := socketsDeAcesso(pids)
	if !ok {
		return "nao consegui ler as conexoes"
	}
	if n > 0 {
		return "acesso remoto em andamento"
	}
	return ""
}

// errAdiado: a instalacao parou antes de mexer em qualquer coisa porque um acesso remoto
// comecou no meio do caminho (instalaApp do Mac confere de novo logo antes de parar o app).
// Nao e falha: nao gasta tentativa.
type errAdiado struct{ motivo string }

func (e errAdiado) Error() string { return "adiado (" + e.motivo + ")" }

// pegaAtualizacaoDoApp entrega (e limpa) o bloco recebido no presence.
func pegaAtualizacaoDoApp() *updateInfo {
	u := appUpdatePendente
	appUpdatePendente = nil
	return u
}

// aplicaAtualizacaoDoApp roda o fluxo inteiro. Chamado SO no ramo de presence do worker,
// inline: enquanto instala, o worker nao faz mais nada (nem a autocura do vigia_cliente,
// que de outro modo poderia tentar subir o servico no meio da troca).
func aplicaAtualizacaoDoApp(u *updateInfo) {
	if u == nil {
		return
	}
	if !appAutoUpdate {
		// macOS: ver appAutoUpdate em plat_darwin.go. Loga uma vez por versao oferecida.
		if appUpdateTries[u.Version] == 0 {
			logln("app %s: oferecido, mas este sistema ainda nao instala o app pelo agente (ignorado)", u.Version)
			appUpdateTries[u.Version] = updateMaxTries
		}
		return
	}
	atual := versaoDoApp()
	if motivo := motivoPularApp(u, atual, appUpdateAplicado, appUpdateTries[u.Version]); motivo != "" {
		return
	}

	// O agente acabou de trocar o proprio binario e tem um restart agendado (~2 min,
	// agendaRestart). A instalacao do app leva minutos e cairia no meio desse restart: no
	// Mac, um kill entre parar e subir os servicos deixa o app em bootout, e um kill entre
	// as duas renomeacoes deixa /Applications sem o app. O agente novo instala no proximo
	// presence, com o caminho livre.
	if updateAplicado != "" {
		if appUpdateTries[u.Version] == 0 {
			logln("app %s: adiado (o agente %s reinicia antes)", u.Version, updateAplicado)
		}
		return
	}

	// Ultima conferencia de acesso, direto nos sockets, nos DOIS sentidos: instalar mata todo
	// AcessoFast.exe da maquina. O presence so prova que ninguem esta acessando ESTA maquina;
	// nao ve o tecnico acessando OUTRA a partir dela (janela de sessao do usuario, fora da
	// arvore do servico). Em 06/10/2026 isso derrubou um atendimento do Ryan. Leitura
	// duvidosa conta como "tem acesso": adia para o proximo presence.
	if motivo := acessoEmAndamento(); motivo != "" {
		logln("app %s: adiado (%s)", u.Version, motivo)
		return
	}

	appUpdateTries[u.Version]++

	if err := verificaAssinaturaDe(u, manifestoCanonicoApp); err != nil {
		logln("app %s REPROVADO na assinatura: %v (nada foi baixado)", u.Version, err)
		return
	}
	logln("app %s: assinatura confere, baixando de %s (instalado: %s)", u.Version, u.URL, atual)

	verificado, err := baixaEConfereComo(u, "acessofast-app-"+u.Version+appPacoteSufixo)
	if err != nil {
		logln("app %s falhou no download/hash: %v (tentativa %d/%d)",
			u.Version, err, appUpdateTries[u.Version], updateMaxTries)
		return
	}
	// O pacote so serve para esta instalacao: sem isto cada versao deixava o seu (o .zip do
	// Mac tem dezenas de MB) no updateDir para sempre. No Windows o instalador pode ainda estar
	// rodando quando chegamos aqui; a remocao falha calada e a limpeza da subida pega depois.
	defer os.Remove(verificado)

	// A conferencia de acesso la de cima ficou para tras: o download pode levar minutos
	// (timeout de 10), e um tecnico que abriu acesso nesse meio-tempo seria derrubado pela
	// instalacao. Confere de novo. Adiar aqui nao conta como tentativa falha.
	if motivo := acessoEmAndamento(); motivo != "" {
		appUpdateTries[u.Version]--
		logln("app %s: adiado depois do download (%s)", u.Version, motivo)
		return
	}

	exe, _ := findRustDeskExe()
	idAntes := rustdeskID

	if err := instalaApp(verificado, u.Version); err != nil {
		var adiado errAdiado
		if errors.As(err, &adiado) {
			appUpdateTries[u.Version]--
		}
		logln("app %s: %v (tentativa %d/%d)", u.Version, err, appUpdateTries[u.Version], updateMaxTries)
		return
	}
	logln("app %s: instalando por cima de %s", u.Version, atual)

	ok := false
	fim := time.Now().Add(appInstalaTimeout)
	for time.Now().Before(fim) {
		time.Sleep(5 * time.Second)
		if clienteVivo() && versaoDoApp() == u.Version {
			ok = true
			break
		}
	}
	if !ok {
		logln("app %s: a instalacao nao se confirmou em %s (servico vivo=%v, versao=%s; tentativa %d/%d)",
			u.Version, appInstalaTimeout, clienteVivo(), versaoDoApp(), appUpdateTries[u.Version], updateMaxTries)
		return
	}
	appUpdateAplicado = u.Version

	// O ID tem que ser o mesmo: e ele que liga a maquina ao cadastro no painel. Se mudar, a
	// revalidacao do main.go (revalidaRustdeskID) cuida da rematricula, mas fica registrado.
	if exe != "" {
		if id, err := getRustDeskID(exe); err != nil {
			logln("app %s instalado; nao consegui reler o ID: %v", u.Version, err)
		} else if id != idAntes {
			logln("ALERTA app %s instalado e o ID MUDOU: %s -> %s", u.Version, idAntes, id)
		} else {
			logln("app %s instalado; ID %s mantido", u.Version, id)
		}
	}
}
