// TODO use github.com/hookenz/gotailwind/v4
package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/gomarkdown/markdown"
	"github.com/gomarkdown/markdown/ast"
	md2html "github.com/gomarkdown/markdown/html"
	"github.com/gomarkdown/markdown/parser"
	"github.com/pancsta/asyncmachine-go/scripts/shared"

	"github.com/pancsta/asyncmachine-go/scripts/gen_website/sitemap"
)

var apiUrl = os.Getenv("AM_DEPLOY_API_URL")
var assetsUrl = os.Getenv("AM_DEPLOY_ASSETS_URL")
var ghAssets = "https://pancsta.github.io/assets/asyncmachine-go"
var assetFileLocation = "assets/asyncmachine-go"

var amMainMenu = sitemap.MainMenu
var slugRe = regexp.MustCompile(`[^a-zA-Z0-9]+`)
var imgAspect = map[string]string{}

const infoIcon = `<svg class=align-bottom xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="1.5" stroke="currentColor" class="size-6" style="width: 25px;display: inline;">
  <path stroke-linecap="round" stroke-linejoin="round" d="m11.25 11.25.041-.02a.75.75 0 0 1 1.063.852l-.708 2.836a.75.75 0 0 0 1.063.853l.041-.021M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0Zm-9-3.75h.008v.008H12V8.25Z"></path>
</svg>`

func init() {
	shared.GoToRootDir()
	// TODO check apiUrl, assetsUrl
}

func main() {
	outputDir := filepath.Join("docs", "website")

	// 1. Create the output directory if it doesn't exist
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		panic(fmt.Errorf("failed to create output directory: %w", err))
	}

	fmt.Printf("Reading image ratios...\n")

	// build filename -> "aspect-[w/h]" class map from local asset files
	filepath.WalkDir(assetFileLocation, func(fpath string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		ext := strings.ToLower(filepath.Ext(name))
		var w, h int
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif":
			f, err := os.Open(fpath)
			if err != nil {
				return nil
			}
			cfg, _, err := image.DecodeConfig(f)
			f.Close()
			if err != nil {
				return nil
			}
			w, h = cfg.Width, cfg.Height
		case ".svg":
			w, h = svgSize(fpath)
		default:
			return nil
		}
		if w == 0 || h == 0 {
			return nil
		}
		imgAspect[name] = "aspect-[" + strconv.Itoa(w) +
			"/" + strconv.Itoa(h) + "]"
		return nil
	})

	fmt.Printf("Rendering README.md files...\n")

	for _, e := range amMainMenu {
		if e.Path == "" {
			continue
		}
		if err := renderFile(e, outputDir); err != nil {
			fmt.Printf("Error rendering %s: %v\n", e.Path, err)
		} else {
			// fmt.Printf("Rendered: %s\n", e.Path)
		}
	}

	fmt.Println("Done.")
}

func renderFile(e sitemap.Entry, outputDir string) error {
	// add README.md to examples with readmes
	if !strings.HasSuffix(e.Path, ".md") {
		e.Path += "/README.md"
	}

	// readme MD

	sourcePath := e.Path
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		return err
	}

	// B. Normalize newlines
	content = markdown.NormalizeNewlines(content)

	// C. Configure Parser
	// Enable common GitHub-like extensions (tables, strikethrough, autolinks)
	extensions := parser.CommonExtensions | parser.AutoHeadingIDs | parser.NoEmptyLineBeforeBlock
	p := parser.NewWithExtensions(extensions)
	p.Opts.ParserHook = ParserHook

	// Parse content into AST
	doc := p.Parse(content)

	// TODO optimize with classes html.New(html.WithClasses(true))

	// D. Configure Renderer
	// We purposely do NOT add a full page skeleton.
	// Default behavior renders an HTML fragment.
	htmlFlags := md2html.CommonFlags | md2html.HrefTargetBlank
	opts := md2html.RendererOptions{
		Flags:          htmlFlags,
		RenderNodeHook: RenderHook,
	}
	renderer := md2html.NewRenderer(opts)

	// Render AST to HTML
	htmlContent := markdown.Render(doc, renderer)

	// E. Generate Flat Filename
	flatName := e.Url + ".html"
	mdPath := filepath.Join(outputDir, e.Url+".md")
	// main page /
	if sourcePath == "README.md" {
		flatName = "index.html"
		mdPath = filepath.Join(outputDir, "index.md")
	}

	// copy source markdown
	if err := os.WriteFile(mdPath, content, 0644); err != nil {
		return err
	}
	outputPath := filepath.Join(outputDir, flatName)

	// fix lists
	ret := strings.ReplaceAll(string(htmlContent), "<ul>",
		`<ul class="ps-5 list-disc list-outside">`)
	ret = strings.ReplaceAll(ret, "<ol>",
		`<ol class="ps-5 list-decimal list-outside">`)

	// fix <code> color
	ret = strings.ReplaceAll(ret, "<code>", `<code class="dark:bg-slate-700 p-1 rounded-sm">`)

	// wrap in layout
	layout, err := os.ReadFile("docs/website/templates/layout.html")
	if err != nil {
		return err
	}
	ret = strings.ReplaceAll(string(layout), "{{ CONTENT }}", ret)
	ret = strings.ReplaceAll(ret, "{{ NAVIGATION }}", renderMainMenu(sourcePath))
	ret, err = processHtml(e, ret)
	if err != nil {
		return err
	}

	// F. Write to file
	return os.WriteFile(outputPath, []byte(ret), 0644)
}

func processHtml(e sitemap.Entry, htmlContent string) (string, error) {
	sourcePath := e.Path

	// update footer dates
	htmlContent = strings.ReplaceAll(htmlContent, "&copy; 2024-2026", "&copy; 2024-"+time.Now().Format("2006"))

	// 2. Load the HTML into goquery
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
	if err != nil {
		log.Fatal(err)
	}

	// latest release
	latestVer, err := getLastPathOfRedirect(
		"https://github.com/pancsta/asyncmachine-go/releases/latest")
	if err == nil {
		doc.Find(".latest-release").SetText(latestVer)
	} else {
		fmt.Printf("Error getting latest release: %v\n", err)
	}

	// golang
	lexerGo := lexers.Get("go")
	if lexerGo == nil {
		lexerGo = lexers.Fallback
	}
	lexerGo = chroma.Coalesce(lexerGo)

	// bash
	lexerBash := lexers.Get("bash")
	if lexerBash == nil {
		lexerBash = lexers.Fallback
	}
	lexerBash = chroma.Coalesce(lexerBash)

	// markdown
	lexerMarkdown := lexers.Get("markdown")
	if lexerMarkdown == nil {
		lexerMarkdown = lexers.Fallback
	}
	lexerMarkdown = chroma.Coalesce(lexerMarkdown)

	// yaml
	lexerYaml := lexers.Get("yaml")
	if lexerYaml == nil {
		lexerYaml = lexers.Fallback
	}
	lexerYaml = chroma.Coalesce(lexerYaml)

	// lexerDotenv := lexers.Get("dotenv")
	// if lexerDotenv == nil {
	// 	lexerDotenv = lexers.Fallback
	// }
	// lexerDotenv = chroma.Coalesce(lexerDotenv)
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}
	// WithClasses(false) puts CSS styles inline (style="color:...")
	// If you want to use a separate CSS file, set this to true.
	formatter := html.New(html.WithClasses(false), html.TabWidth(4))

	// sort by longest
	menuSorted := make([]sitemap.Entry, len(amMainMenu))
	copy(menuSorted, amMainMenu)
	sort.Slice(menuSorted, func(i, j int) bool {
		return len(menuSorted[i].Path) > len(menuSorted[j].Path)
	})

	// highlight code
	doc.Find("pre > code.language-go").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerGo, formatter, style)
	})
	doc.Find("pre > code.language-bash").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerBash, formatter, style)
	})
	doc.Find("pre > code.language-dotenv").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerBash, formatter, style)
	})
	doc.Find("pre > code.language-markdown").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerMarkdown, formatter, style)
	})
	doc.Find("pre > code.language-yaml").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerYaml, formatter, style)
	})
	doc.Find("pre > code.language-yml").Each(func(i int, s *goquery.Selection) {
		highlightCode(s, lexerYaml, formatter, style)
	})
	doc.Find("pre > code").Parent().AddClass("p-2 rounded-lg overflow-x-auto")
	// TODO add Graph Query Language highliting (custom made)

	// fix ULs and H1
	doc.Find("#page-content > ul").RemoveClass("ps-5")

	// fix readme headers
	if !strings.Contains(sourcePath, "/") {
		firstP := doc.Find("#page-content > p")
		doc.Find("#page-content > h1").PrevAll().Remove().End().Remove()
		title := "/" + e.Path
		// main readme
		if sourcePath == "README.md" {
			title = "/"
			content := doc.Find("#page-content")
			content.PrependHtml("<hr/>")
			content.PrependNodes(firstP.Get(0))
			content.PrependHtml("<h2>How Does It Work?<h2>")
		}
		doc.Find("h1").SetText(title)
	} else if sourcePath == "docs/release-notes.md" {
		doc.Find("#page-content > h1").Remove()
		doc.Find("h1").SetText("/" + e.Path)
	} else {
		if sourcePath == "pkg/machine/README.md" {
			// remove "cd /"
			doc.Find("#page-content > p").Slice(0, 1).Remove()
			// add <hr>
			doc.Find("#page-content > p").Slice(0, 1).AfterHtml("<hr>")
		}
		// nested readmes
		doc.Find("#page-content > blockquote").First().PrevAll().Remove().End().Remove()
		doc.Find("#page-content > h1").Remove()
		doc.Find("h1").SetText("/" + e.Path)
	}

	// example source links
	if strings.HasPrefix(sourcePath, "examples/") && strings.HasSuffix(sourcePath, "README.md") &&
		sourcePath != "examples/README.md" {

		suffix := strings.TrimSuffix(sourcePath, "/README.md")
		ghUrl := "https://github.com/pancsta/asyncmachine-go/tree/main/" + suffix
		cAmUrl := fmt.Sprintf("%s/pkg/github.com/pancsta/asyncmachine-go/%s.html", apiUrl, suffix)
		// http://code.asyncmachine.dev.local:15834/pkg/github.com/pancsta/asyncmachine-go/examples/wasm.html
		doc.Find("h1 + div").PrependHtml(`
		  <ul class="ps-5 list-disc list-outside">
				<li>Code: <a href="` + cAmUrl + `">code.asyncmachine.dev</a></li>
				<li>Code: <a href="` + ghUrl + `">GitHub</a></li>
			</ul>
		`)
	}

	// fix readme suffix
	// doc.Find("#monorepo").NextFiltered("ul").Next().NextAll().Remove().End().Remove()

	// fix H3 > A IDs (examples)
	doc.Find("h3 > a").Each(func(i int, s *goquery.Selection) {
		text := s.Text()
		// change non a-z to -
		id := slugRe.ReplaceAllString(text, "-")
		s.Parent().SetAttr("id", strings.ToLower(id))
	})

	// rewrite links
	doc.Find("#page-content a[href]:not(.skip)").Each(func(i int, s *goquery.Selection) {
		href := s.AttrOr("href", "")

		// imgs to github
		ghUrl := "https://github.com/pancsta/asyncmachine-go/blob/main"
		if strings.HasPrefix(href, ghUrl) {
			href = strings.TrimPrefix(href, ghUrl)
		}

		// if strings.Contains(href, "expense_test") {
		// 	print()
		// }

		// skip external and local
		if strings.HasPrefix(href, "http") || strings.HasPrefix(href, "#") {
			return
		}

		for _, e := range menuSorted {
			if e.Path == "" {
				continue
			}

			// to github
			if (strings.HasSuffix(href, "_test.go") && strings.HasPrefix(href, "/")) ||
				// code exceptions (no Go code)
				href == "/examples/benchmark_state_source" {

				s.SetAttr("href", fmt.Sprintf(ghUrl+"%s", href))
				// fmt.Printf("github link %s\n", href)
				return
			}

			// to code
			if (strings.HasSuffix(href, ".go") || strings.HasSuffix(href, ".json")) &&
				strings.HasPrefix(href, "/") {

				s.SetAttr("href", fmt.Sprintf("%s/src/github.com/pancsta/asyncmachine-go%s.html", apiUrl, href))
				// fmt.Printf("code link %s\n", href)
				return
			}

			// to slugs
			href2 := strings.TrimPrefix(href, "/")
			path2 := e.Path
			// no readme magic for examples
			isExample := strings.HasPrefix(e.Path, "examples")
			if !isExample {
				path2 = strings.TrimSuffix(path2, "README.md")
			}
			if (strings.HasPrefix(e.Path, href2) && !isExample) ||
				(strings.HasPrefix(href2, path2) && path2 != "") {

				// if strings.Contains(href2, "tree_state") {
				// 	print()
				// }
				newHref := "/" + e.Url
				if strings.Contains(href2, "#") {
					newHref += href2[strings.Index(href2, "#"):]
				}
				s.SetAttr("href", newHref)
				// fmt.Printf("link %s -> %s\n", href, newHref)
				return
			}
		}

		// to assets
		if strings.HasPrefix(href, ghAssets) {
			s.SetAttr("href", strings.Replace(href,
				ghAssets, assetsUrl, 1))
			// fmt.Printf("code link %s\n", href)
			return
		}

		// some dirs to code
		if !strings.Contains(href, ".") &&
			(strings.HasPrefix(href, "/tools") ||
				strings.HasPrefix(href, "/pkg") ||
				strings.HasPrefix(href, "/examples")) {

			s.SetAttr("href", fmt.Sprintf("%s/pkg/github.com/pancsta/asyncmachine-go%s.html", apiUrl, href))
			// fmt.Printf("code dir link %s\n", href)
			return
		}

		// log err, fallback to github
		fmt.Printf("unhandled link %s\n", href)
		s.SetAttr("href", "https://github.com/pancsta/asyncmachine-go/tree/main"+href)
	})
	doc.Find("#footer-packages a").Each(func(i int, s *goquery.Selection) {
		s.SetAttr("href", fmt.Sprintf(
			"%s/pkg/github.com/pancsta/asyncmachine-go/pkg/%s.html", apiUrl, s.Text(),
		))
	})
	doc.Find("#footer-tools a").Each(func(i int, s *goquery.Selection) {
		s.SetAttr("href", fmt.Sprintf(
			"%s/pkg/github.com/pancsta/asyncmachine-go/tools/%s.html", apiUrl, s.Text(),
		))
	})
	doc.Find("header a:contains(APIs)").SetAttr("href", apiUrl)

	// redir images to assets
	doc.Find("#page-content source[srcset^=" + ghAssets + "]").Each(func(i int, s *goquery.Selection) {
		// TODO strings.Replace(href, "?raw=true", "", 1)
		s.SetAttr("srcset", strings.Replace(s.AttrOr("srcset", ""), ghAssets, assetsUrl, 1))
	})
	rmGetParams := regexp.MustCompile(`\?.*$`)
	doc.Find(fmt.Sprintf(`#page-content img[src^="%s"]`, ghAssets)).Each(func(i int, s *goquery.Selection) {
		// TODO gif via alt="TUI Debugger"
		// TODO strings.Replace(href, "?raw=true", "", 1)
		src := s.AttrOr("src", "")
		s.SetAttr("src", strings.Replace(src, ghAssets, assetsUrl, 1))

		// set ratio
		fname := rmGetParams.ReplaceAllString(path.Base(src), "")
		if cls, ok := imgAspect[fname]; ok {
			s.AddClass(cls)
		}
	})

	// redir links to assets
	doc.Find(fmt.Sprintf(`#page-content a[href^="%s"]`, ghAssets)).Each(func(i int, s *goquery.Selection) {
		src := s.AttrOr("href", "")
		s.SetAttr("href", strings.Replace(src, ghAssets, assetsUrl, 1))
	})

	// parse github alerts
	doc.Find(`blockquote:contains("[!NOTE]")`).Each(func(i int, s *goquery.Selection) {
		s.Prev().AddClass("mb-1")
		h, _ := s.Html()
		text := strings.ReplaceAll(
			strings.ReplaceAll(strings.TrimSpace(h), "[!NOTE]", ""),
			"<p></p>", "")

		alert := `
		<blockquote class="border-l-3 border-blue-500 pl-3 pb-2">
			<p class="text-blue-500 mb-1 py-1">
				` + infoIcon + ` Note
			</p>
			<p>` + text + `</p>
		</blockquote>`

		s.ReplaceWithHtml(alert)
	})

	// TODO force dark imgs
	doc.Find("picture").Each(func(i int, s *goquery.Selection) {
		img := s.Find("img")
		href := img.AttrOr("src", "")
		img.SetAttr("src", strings.ReplaceAll(href, "light", "dark"))
		s.ReplaceWithNodes(img.Nodes...)
	})

	// style tables from markdown
	doc.Find("#page-content table").Each(func(i int, s *goquery.Selection) {
		s.AddClass("w-full my-4 text-sm text-left border-collapse border border-gray-300 dark:border-gray-700")
		s.Find("thead").AddClass("text-xs uppercase bg-gray-200 dark:bg-gray-700")
		s.Find("th").AddClass("px-3 py-2 font-bold border border-gray-300 dark:border-gray-700")
		s.Find("td").AddClass("px-3 py-2 align-top border border-gray-300 dark:border-gray-700")
		s.Find("tbody tr").AddClass("even:bg-gray-200/50 dark:even:bg-gray-800/50")
	})

	// 6. output the modified HTML
	// We use Find("html") to get the whole document string including <html> tags
	htmlEl := doc.Find("html")
	result, err := htmlEl.Html()
	if err != nil {
		log.Fatal(err)
	}

	return fmt.Sprintf(`<html lang="%s" class="%s">%s</html>`,
		htmlEl.AttrOr("lang", ""),
		htmlEl.AttrOr("class", ""),
		result), nil
}

func highlightCode(
	s *goquery.Selection, lexer chroma.Lexer, formatter *html.Formatter,
	style *chroma.Style,
) {
	// Get the raw source code text inside the <code> block
	sourceCode := s.Text()

	// Highlight the code using Chroma
	iterator, err := lexer.Tokenise(nil, sourceCode)
	if err != nil {
		log.Printf("Tokenization error: %v", err)
		return
	}

	var buf bytes.Buffer
	err = formatter.Format(&buf, style, iterator)
	if err != nil {
		log.Printf("Formatting error: %v", err)
		return
	}
	highlightedHTML := buf.String()

	// 5. Replace the original block.
	// Since Chroma generates its own <pre> wrapper, we usually want to
	// replace the parent <pre> of our <code> selection to avoid <pre><pre>...</pre></pre>
	s.Parent().ReplaceWithHtml(highlightedHTML)
}

func renderMainMenu(sourcePath string) string {
	selected := "flex-shrink-0 px-4 py-2 text-sm font-semibold text-white bg-blue-600 dark:text-black dark:bg-sunlit-clay-400 rounded-full shadow-md"
	normal := "flex-shrink-0 px-4 py-2 text-sm text-gray-400 hover:text-white hover:bg-gray-700/80 dark:hover:bg-sunlit-clay-700/80 rounded-full transition-all duration-200"

	ret := ""
	for _, e := range amMainMenu {
		if e.SkipMenu {

			continue
		}
		// separator
		if e.Path == "" {
			ret += `<span class="p-1">•</span>`
			ret += "\n"

			continue
		}
		class := normal
		if e.Path == sourcePath {
			ret += fmt.Sprintf(`
			<script>
            window.pageSlug = "%s";
			</script>`, e.Url)
			class = selected
		}
		if e.Bold {
			class += " font-bold text-sunlit-clay-400"
		} else {
			class += " font-medium"
		}
		name := e.Url
		if e.Url == "" {
			name = "/"
		}
		ret += fmt.Sprintf(`<a href="/%s" class="%s" id=nav-%s>%s</a>`, e.Url, class, e.Url, name)
		ret += "\n"
	}

	return mainMenuPre + ret + mainMenuPost
}

const mainMenuPre = `
    <div class="w-full flex justify-center pt-6 px-4 pointer-events-none">
        <nav class="pointer-events-auto bg-gray-800/90 backdrop-blur-md border border-gray-700/50 p-1.5 rounded-full shadow-2xl overflow-x-auto max-w-full no-scrollbar">
            <div class="flex space-x-1">
`

const mainMenuPost = `
            </div>
        </nav>
    </div>
`

// <details> fix
// TODO https://github.com/gomarkdown/markdown/issues/276

func ParserHook(data []byte) (ast.Node, []byte, int) {
	if node, d, n := parseDetails(data); node != nil {
		return node, d, n
	}
	return nil, nil, 0
}

type Details struct {
	ast.Container
}

const (
	detailsBegin = "<details>"
	detailsEnd   = "</details>"
)

func parseDetails(data []byte) (ast.Node, []byte, int) {
	if !bytes.HasPrefix(data, []byte(detailsBegin)) {
		return nil, nil, 0
	}
	start := len(detailsBegin)
	end := bytes.Index(data[start:], []byte(detailsEnd)) + start
	if end < 0 {
		return nil, nil, 0
	}
	return &Details{}, data[start:end], end + len(detailsEnd)
}

func RenderHook(w io.Writer, node ast.Node, entering bool) (ast.WalkStatus, bool) {
	switch n := node.(type) {
	case *Details:
		renderDetails(w, n, entering)
		return ast.GoToNext, true
	}
	return ast.GoToNext, false
}

func renderDetails(w io.Writer, details *Details, entering bool) {
	if entering {
		io.WriteString(w, detailsBegin)
	} else {
		io.WriteString(w, detailsEnd)
	}
}

func getLastPathOfRedirect(targetURL string) (string, error) {
	// 1. Make the GET request
	// http.Get automatically follows up to 10 redirects
	resp, err := http.Get(targetURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	// 2. Extract the final URL from the response
	// resp.Request.URL is the final URL object after all redirects
	finalURL := resp.Request.URL

	// 3. Get the last element of the path using path.Base
	// Example: /kubernetes/kubernetes -> "kubernetes"
	lastPart := path.Base(finalURL.Path)

	return lastPart, nil
}

// svgSize returns the width and height of an SVG file by parsing its root
// element's width/height attributes, falling back to the viewBox.
func svgSize(fpath string) (int, int) {
	f, err := os.Open(fpath)
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	type svgElem struct {
		Width   string `xml:"width,attr"`
		Height  string `xml:"height,attr"`
		ViewBox string `xml:"viewBox,attr"`
	}
	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Local != "svg" {
			break
		}
		var elem svgElem
		if err := dec.DecodeElement(&elem, &se); err != nil {
			break
		}
		w, _ := strconv.Atoi(strings.Split(elem.Width, ".")[0])
		h, _ := strconv.Atoi(strings.Split(elem.Height, ".")[0])
		if w > 0 && h > 0 {
			return w, h
		}
		// fall back to viewBox: "minX minY width height"
		parts := strings.Fields(elem.ViewBox)
		if len(parts) == 4 {
			w, _ = strconv.Atoi(strings.Split(parts[2], ".")[0])
			h, _ = strconv.Atoi(strings.Split(parts[3], ".")[0])
		}
		return w, h
	}
	return 0, 0
}
