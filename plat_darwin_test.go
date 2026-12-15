//go:build darwin

// Espelho do plat_windows_test.go para o lado macOS. Roda no runner macOS do CI —
// a maquina Windows de quem programa nao executa isto, por isso o gate do CI roda os
// testes NOS DOIS sistemas, e nao so no de quem abriu o PR.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Mesma razao do teste irmao no Windows: estes sao os arquivos que a maquina do
// cliente tem no disco. Se um deles mudar de lugar numa atualizacao, o agente sobe
// sem achar token nem rustdesk_id e se comporta como recem instalado — pede matricula
// de novo numa maquina que ja estava adotada, e o suporte vai atras de um fantasma.
// Mudar qualquer caminho daqui tem que ser decisao consciente, com migracao junto,
// nunca efeito colateral de outra mexida.
func TestCaminhosDarwinNaoMudaram(t *testing.T) {
	casos := map[string]struct{ got, want string }{
		"baseDir":     {baseDir, "/Library/Application Support/AcessoFast"},
		"tokenFile":   {tokenFile, "/Library/Application Support/AcessoFast/agent.token"},
		"ridFile":     {ridFile, "/Library/Application Support/AcessoFast/rustdesk_id"},
		"logFile":     {logFile, "/Library/Application Support/AcessoFast/agent.log"},
		"pendingFile": {pendingFile, "/Library/Application Support/AcessoFast/rotate.pending"},
		"holdFile":    {holdFileReal, "/Library/Application Support/AcessoFast/hold.until"},
		"updateDir":   {updateDir, "/Library/Application Support/AcessoFast/update"},
	}
	for nome, c := range casos {
		if c.got != c.want {
			t.Errorf("%s = %q, esperava %q", nome, c.got, c.want)
		}
	}
}

// O rotulo do LaunchDaemon do agente e um contrato com o .pkg: o plist instalado usa
// este mesmo texto. Se divergirem, o auto-update troca o binario e NAO consegue
// reiniciar o servico — a maquina fica na versao velha rodando, sem erro visivel, ate
// alguem reiniciar na mao.
func TestRotuloDoLaunchDaemonEOContratoComOPkg(t *testing.T) {
	if agentLaunchdLabel != "br.com.acessofast.agent" {
		t.Errorf("agentLaunchdLabel = %q — se mudou de proposito, o plist do .pkg tem que mudar junto",
			agentLaunchdLabel)
	}
}

// Nenhum processo do app = nenhum socket, e isso e leitura valida (como no Windows). Antes
// dava "nao consegui ler", e a atualizacao do app ficava adiada para sempre justamente no
// Mac com o app parado ou quebrado.
func TestLsofSemProcessoEZeroValido(t *testing.T) {
	n, ok := lsofSockets(map[uint32]bool{}, portaIgnoradaNoAcesso)
	if !ok || n != 0 {
		t.Errorf("lsofSockets(vazio) = (%d, %v), esperava (0, true)", n, ok)
	}
}

// rodaScriptRestart roda o scriptRestart de verdade (o /bin/sh do Mac), sem a espera de 2
// minutos e com um launchctl falso que registra as chamadas. criaMarca: o launchctl falso
// faz o papel do agente novo que sobe e grava a marca de vida.
func rodaScriptRestart(t *testing.T, criaMarca bool) (dir string) {
	t.Helper()
	dir = t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	falso := "#!/bin/sh\necho \"$@\" >> \"" + filepath.Join(dir, "chamadas") + "\"\n"
	if criaMarca {
		falso += "touch \"" + filepath.Join(dir, "vivo") + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(falso), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "agent")
	_ = os.WriteFile(exe, []byte("novo"), 0o755)
	_ = os.WriteFile(exe+".old", []byte("antigo"), 0o755)

	script := strings.Replace(scriptRestart, "sleep 120", "true", 1)
	script = strings.Replace(script, `-lt 120`, `-lt 2`, 1)
	cmd := exec.Command("/bin/sh", "-c", script, "sh",
		exe, exe+".old", filepath.Join(dir, "vivo"), "2026.12.03-abc1234", "system/br.com.acessofast.agent",
		filepath.Join(dir, "recusado"))
	cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script: %v (%s)", err, out)
	}
	return dir
}

func TestScriptRestartDevolveOAntigoQuandoONovoNaoSobe(t *testing.T) {
	dir := rodaScriptRestart(t, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "agent")); string(b) != "antigo" {
		t.Errorf("agent = %q, esperava o antigo de volta", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent.old")); err == nil {
		t.Error(".old devia ter voltado para o lugar")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "recusado")); string(b) != "2026.12.03-abc1234" {
		t.Errorf("recusado = %q, esperava a versao que caiu", b)
	}
	chamadas, _ := os.ReadFile(filepath.Join(dir, "chamadas"))
	if n := strings.Count(string(chamadas), "kickstart -k system/br.com.acessofast.agent"); n != 2 {
		t.Errorf("kickstart %d vezes, esperava 2 (sobe o novo, sobe o antigo): %q", n, chamadas)
	}
}

func TestScriptRestartMantemONovoQueSobe(t *testing.T) {
	dir := rodaScriptRestart(t, true)
	if b, _ := os.ReadFile(filepath.Join(dir, "agent")); string(b) != "novo" {
		t.Errorf("agent = %q, esperava o novo", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "recusado")); err == nil {
		t.Error("anotou como recusada uma versao que subiu")
	}
}
