//go:build darwin

package main

// O anuncio com imagem (janela propria desenhada na sessao do usuario) so existe no
// Windows (anuncio_lanca_windows.go / anuncio_ui_windows.go). No macOS:

// lancaAnuncioNaSessao devolve false, e aviso.go cai no dialogo de texto da sessao
// grafica (entregaAviso, em plat_darwin.go): a mesma mensagem, sem a imagem.
func lancaAnuncioNaSessao(a *avisoServidor) bool { return false }

// rodarAnuncioUI: o subcomando "mostrar-anuncio" nao e usado no macOS. Se alguem o
// chamar, nao faz nada e sai.
func rodarAnuncioUI(string) {}
