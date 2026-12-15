// AcessoFast — de que plataforma e este executavel?
//
// Sem build tag: a funcao e pura e precisa de teste rodando em qualquer maquina.
//
// EXISTE POR CAUSA DE UM CASO REAL (01/09/2026). O servidor ofereceu a um agente
// macOS o binario do WINDOWS: o catalogo so tinha releases 'windows' e a funcao que
// resolve o alvo chutava essa plataforma quando nao reconhecia o SO. O agente
// conferiu a assinatura (confere — e o mesmo arquivo, so que do outro sistema),
// conferiu o sha256 (confere), trocou o proprio binario e morreu no restart
// seguinte: o launchd nao executa um PE.
//
// Assinatura e hash provam PROCEDENCIA, nao APLICABILIDADE. Faltava perguntar se o
// arquivo sequer roda aqui.
package main

import (
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	formatoPE           = "pe"    // Windows
	formatoMachO        = "macho" // macOS, uma arquitetura
	formatoUniversal    = "macho-universal"
	formatoDesconhecido = "desconhecido"
)

// formatoDoBinario olha os primeiros bytes e diz o que o arquivo e. Nao valida o
// resto: o objetivo nao e provar que o binario e bom, e sim recusar o que e
// obviamente de outro sistema antes de sobrescrever o agente em execucao.
func formatoDoBinario(cabecalho []byte) string {
	if len(cabecalho) >= 2 && cabecalho[0] == 'M' && cabecalho[1] == 'Z' {
		return formatoPE
	}
	if len(cabecalho) >= 4 {
		switch binary.BigEndian.Uint32(cabecalho[:4]) {
		case 0xFEEDFACE, 0xFEEDFACF, 0xCEFAEDFE, 0xCFFAEDFE:
			return formatoMachO
		case 0xCAFEBABE, 0xBEBAFECA:
			// Binario "gordo": varias arquiteturas no mesmo arquivo. E o que o
			// nosso build macOS produz (lipo de arm64 + Intel).
			return formatoUniversal
		}
	}
	return formatoDesconhecido
}

// formatoAceitoAqui diz se um formato roda nesta plataforma. A lista vem de
// plat_windows.go / plat_darwin.go.
func formatoAceitoAqui(formato string) bool {
	for _, ok := range formatosAceitos {
		if formato == ok {
			return true
		}
	}
	return false
}

// confereArquiteturaMachO exige que o Mach-O rode NESTA maquina: o simples tem que ser
// de 64 bits e da arquitetura dela; o universal tem que trazer a fatia dela.
//
// O formato sozinho nao basta. Um release so arm64 num Mac Intel passa no formato, o
// launchd responde "Bad CPU type" e relanca o agente a cada 10s, para sempre — o mesmo
// incidente de 01/09, com outro arquivo. No app e pior: o bundle antigo sai do lugar e
// o Mac fica sem acesso remoto.
//
// goarch e o runtime.GOARCH do agente. O agente sai universal, entao roda nativo e a
// arquitetura dele e a da maquina. (Um agente so Intel rodando no Rosetta pediria a
// fatia Intel, que tambem roda ali: o erro possivel e recusar demais, nunca de menos.)
func confereArquiteturaMachO(r io.ReaderAt, goarch string) error {
	var quer macho.Cpu
	switch goarch {
	case "arm64":
		quer = macho.CpuArm64
	case "amd64":
		quer = macho.CpuAmd64
	default:
		return fmt.Errorf("arquitetura %q nao suportada no Mac", goarch)
	}

	fat, err := macho.NewFatFile(r)
	if err == nil {
		defer fat.Close()
		var tem []string
		for _, a := range fat.Arches {
			if a.Cpu == quer {
				return nil
			}
			tem = append(tem, a.Cpu.String())
		}
		return fmt.Errorf("universal sem a fatia %s (tem %v)", quer, tem)
	}
	if !errors.Is(err, macho.ErrNotFat) {
		return fmt.Errorf("universal ilegivel: %w", err)
	}

	f, err := macho.NewFile(r)
	if err != nil {
		return fmt.Errorf("Mach-O ilegivel: %w", err)
	}
	defer f.Close()
	if f.Magic != macho.Magic64 {
		return fmt.Errorf("Mach-O de 32 bits (%s): o macOS atual nao roda", f.Cpu)
	}
	if f.Cpu != quer {
		return fmt.Errorf("Mach-O de %s, esta maquina e %s", f.Cpu, quer)
	}
	return nil
}
