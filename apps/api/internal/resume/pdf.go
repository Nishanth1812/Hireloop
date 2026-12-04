package resume

import (
	"bytes"
	"fmt"
	"strings"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/transform"
)

const pdfLinesPerPage = 48

// RenderTailoredPDF writes selectable résumé text with a built-in PDF font.
// WinAnsi keeps the file small; characters outside that encoding become '?'.
func RenderTailoredPDF(sections Sections) ([]byte, error) {
	markdown, err := RenderTailoredMarkdown(sections)
	if err != nil {
		return nil, err
	}
	lines := tailoredPDFLines(markdown)
	if len(lines) == 0 {
		lines = []string{"Résumé"}
	}
	pages := make([][]string, 0, (len(lines)+pdfLinesPerPage-1)/pdfLinesPerPage)
	for len(lines) > 0 {
		count := min(pdfLinesPerPage, len(lines))
		pages = append(pages, lines[:count])
		lines = lines[count:]
	}

	objects := [][]byte{
		[]byte("<< /Type /Catalog /Pages 2 0 R >>"),
		{},
		[]byte("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding /ToUnicode 4 0 R >>"),
		pdfStream([]byte(pdfToUnicodeCMap)),
	}
	pageRefs := make([]string, 0, len(pages))
	for index, pageLines := range pages {
		pageObject := 5 + index*2
		contentObject := pageObject + 1
		pageRefs = append(pageRefs, fmt.Sprintf("%d 0 R", pageObject))
		content := pdfPageContent(pageLines)
		objects = append(objects,
			[]byte(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", contentObject)),
			pdfStream(content),
		)
	}
	objects[1] = []byte(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(pageRefs, " "), len(pages)))
	return assemblePDF(objects), nil
}

func tailoredPDFLines(markdown string) []string {
	var lines []string
	for _, line := range strings.Split(markdown, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		} else if strings.HasPrefix(line, "- ") {
			line = "• " + strings.TrimPrefix(line, "- ")
		}
		if len([]rune(line)) <= 92 {
			lines = append(lines, line)
			continue
		}
		for len(line) > 0 {
			runes := []rune(line)
			if len(runes) <= 92 {
				lines = append(lines, line)
				break
			}
			cut := 92
			for cut > 0 && runes[cut] != ' ' {
				cut--
			}
			if cut == 0 {
				cut = 92
			}
			lines = append(lines, string(runes[:cut]))
			line = strings.TrimSpace(string(runes[cut:]))
		}
	}
	return lines
}

func pdfPageContent(lines []string) []byte {
	var content bytes.Buffer
	content.WriteString("BT\n/F1 11 Tf\n14 TL\n50 742 Td\n")
	for index, line := range lines {
		if index > 0 {
			content.WriteString("T*\n")
		}
		encoded, _, _ := transform.Bytes(encoding.ReplaceUnsupported(charmap.Windows1252.NewEncoder()), []byte(line))
		content.WriteByte('(')
		for _, value := range encoded {
			if value == '(' || value == ')' || value == '\\' {
				content.WriteByte('\\')
			}
			if value >= 0x20 || value == '\t' {
				content.WriteByte(value)
			}
		}
		content.WriteString(") Tj\n")
	}
	content.WriteString("ET\n")
	return content.Bytes()
}

func pdfStream(body []byte) []byte {
	var stream bytes.Buffer
	fmt.Fprintf(&stream, "<< /Length %d >>\nstream\n", len(body))
	stream.Write(body)
	stream.WriteString("\nendstream")
	return stream.Bytes()
}

func assemblePDF(objects [][]byte) []byte {
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")
	offsets := make([]int, len(objects)+1)
	for index, object := range objects {
		offsets[index+1] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n", index+1)
		pdf.Write(object)
		pdf.WriteString("\nendobj\n")
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return pdf.Bytes()
}

const pdfToUnicodeCMap = `/CIDInit /ProcSet findresource begin
12 dict begin
begincmap
/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def
/CMapName /HireloopWinAnsi def
/CMapType 2 def
1 begincodespacerange
<00> <FF>
endcodespacerange
2 beginbfrange
<20> <7E> <0020>
<A0> <FF> <00A0>
endbfrange
32 beginbfchar
<80> <20AC>
<81> <0081>
<82> <201A>
<83> <0192>
<84> <201E>
<85> <2026>
<86> <2020>
<87> <2021>
<88> <02C6>
<89> <2030>
<8A> <0160>
<8B> <2039>
<8C> <0152>
<8D> <008D>
<8E> <017D>
<8F> <008F>
<90> <0090>
<91> <2018>
<92> <2019>
<93> <201C>
<94> <201D>
<95> <2022>
<96> <2013>
<97> <2014>
<98> <02DC>
<99> <2122>
<9A> <0161>
<9B> <203A>
<9C> <0153>
<9D> <009D>
<9E> <017E>
<9F> <0178>
endbfchar
endcmap
CMapName currentdict /CMap defineresource pop
end
end`
