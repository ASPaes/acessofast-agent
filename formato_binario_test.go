package main

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"testing"
)

// Os bytes sao os de verdade: "MZ" abre todo executavel do Windows, e os quatro
// magicos do Mach-O sao os que a Apple documenta.
func TestFormatoDoBinario(t *testing.T) {
	casos := []struct {
		nome     string
		bytes    []byte
		esperado string
	}{
		{"exe do Windows", []byte{'M', 'Z', 0x90, 0x00}, formatoPE},
		{"Mach-O 64 bits", []byte{0xCF, 0xFA, 0xED, 0xFE}, formatoMachO},
		{"Mach-O 32 bits", []byte{0xCE, 0xFA, 0xED, 0xFE}, formatoMachO},
		{"Mach-O universal", []byte{0xCA, 0xFE, 0xBA, 0xBE}, formatoUniversal},
		{"vazio", nil, formatoDesconhecido},
		{"curto demais", []byte{'M'}, formatoDesconhecido},
		{"texto", []byte("<!DOCTYPE html>"), formatoDesconhecido},
	}
	for _, c := range casos {
		if got := formatoDoBinario(c.bytes); got != c.esperado {
			t.Errorf("%s: formatoDoBinario = %q, esperava %q", c.nome, got, c.esperado)
		}
	}
}

// O CASO REAL de 01/09/2026: o servidor ofereceu o .exe do Windows a um Mac. Este
// teste fixa que cada plataforma so aceita o que ela consegue executar.
func TestFormatoAceitoAquiRecusaODaOutraPlataforma(t *testing.T) {
	if !formatoAceitoAqui(formatoDoBinario([]byte{'M', 'Z'})) &&
		!formatoAceitoAqui(formatoUniversal) && !formatoAceitoAqui(formatoMachO) {
		t.Fatal("esta plataforma nao aceita formato nenhum — a lista esta vazia")
	}
	if formatoAceitoAqui(formatoDesconhecido) {
		t.Error("formato desconhecido nunca pode ser aceito")
	}
	// Um dos dois tem que ser recusado: nenhuma plataforma roda os dois.
	aceitaPE := formatoAceitoAqui(formatoPE)
	aceitaMach := formatoAceitoAqui(formatoMachO)
	if aceitaPE == aceitaMach {
		t.Errorf("PE e Mach-O nao podem ter o mesmo veredito (pe=%v macho=%v)", aceitaPE, aceitaMach)
	}
}

// machoSimples monta o cabecalho de um Mach-O de 64 bits (little-endian, como o que o
// compilador da Apple gera), sem comando de carga nenhum: e o minimo que o debug/macho le.
func machoSimples(cpu macho.Cpu) []byte {
	b := make([]byte, 32)
	binary.LittleEndian.PutUint32(b[0:], macho.Magic64)
	binary.LittleEndian.PutUint32(b[4:], uint32(cpu))
	binary.LittleEndian.PutUint32(b[12:], uint32(macho.TypeExec))
	return b
}

// macho32 e o mesmo cabecalho de 32 bits (28 bytes), que o macOS atual nao executa.
func macho32(cpu macho.Cpu) []byte {
	b := make([]byte, 28)
	binary.LittleEndian.PutUint32(b[0:], macho.Magic32)
	binary.LittleEndian.PutUint32(b[4:], uint32(cpu))
	binary.LittleEndian.PutUint32(b[12:], uint32(macho.TypeExec))
	return b
}

// universal junta fatias num binario "gordo": cabecalho big-endian com a tabela fat_arch
// e cada fatia num deslocamento alinhado a 4 KiB, como o lipo faz.
func universal(fatias ...[]byte) []byte {
	const alinha = 4096
	cab := make([]byte, 8+20*len(fatias))
	binary.BigEndian.PutUint32(cab[0:], macho.MagicFat)
	binary.BigEndian.PutUint32(cab[4:], uint32(len(fatias)))
	corpo := []byte{}
	desloc := alinha
	for i, f := range fatias {
		e := cab[8+20*i:]
		binary.BigEndian.PutUint32(e[0:], binary.LittleEndian.Uint32(f[4:]))
		binary.BigEndian.PutUint32(e[8:], uint32(desloc))
		binary.BigEndian.PutUint32(e[12:], uint32(len(f)))
		binary.BigEndian.PutUint32(e[16:], 12)
		corpo = append(corpo, make([]byte, desloc-alinha-len(corpo))...)
		corpo = append(corpo, f...)
		desloc += alinha
	}
	out := append(cab, make([]byte, alinha-len(cab))...)
	return append(out, corpo...)
}

// O formato sozinho deixava passar um release que nao roda NESTE Mac: so arm64 num Intel
// (ou o contrario), um 32 bits, um universal sem a fatia da maquina. Qualquer um desses
// trocado no lugar do agente vira "Bad CPU type" e relancamento a cada 10s, para sempre.
func TestConfereArquiteturaMachO(t *testing.T) {
	arm := machoSimples(macho.CpuArm64)
	intel := machoSimples(macho.CpuAmd64)
	casos := []struct {
		nome   string
		bin    []byte
		goarch string
		passa  bool
	}{
		{"arm64 no Apple Silicon", arm, "arm64", true},
		{"arm64 no Intel", arm, "amd64", false},
		{"Intel no Intel", intel, "amd64", true},
		{"Intel no Apple Silicon (Rosetta nao conta)", intel, "arm64", false},
		{"32 bits", macho32(macho.Cpu386), "amd64", false},
		{"universal arm64+Intel no Apple Silicon", universal(arm, intel), "arm64", true},
		{"universal arm64+Intel no Intel", universal(arm, intel), "amd64", true},
		{"universal so com arm64 no Intel", universal(arm), "amd64", false},
		{"universal sem nada da maquina", universal(macho32(macho.Cpu386)), "arm64", false},
		{"lixo com magico de universal", []byte{0xCA, 0xFE, 0xBA, 0xBE, 0, 0, 0, 9}, "arm64", false},
		{"arquitetura que nao e de Mac", arm, "386", false},
	}
	for _, c := range casos {
		err := confereArquiteturaMachO(bytes.NewReader(c.bin), c.goarch)
		if c.passa && err != nil {
			t.Errorf("%s: recusou (%v), devia passar", c.nome, err)
		}
		if !c.passa && err == nil {
			t.Errorf("%s: passou, devia recusar", c.nome)
		}
	}
}
