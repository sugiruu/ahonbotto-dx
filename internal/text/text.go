// Package text builds platform-independent replies for slash commands.
package text

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Release builds set version to the packaged tag through the Go linker.
var version = "dev"

// Command describes an entry in the help and usage catalog.
type Command struct {
	Name, Description string
	Usage             string // Arguments following the slash command name.
	Voice             bool
}

// Request contains command arguments, interaction identity and help metadata.
type Request struct {
	Name, Argument, InteractionID, AuthorID, AvatarURL string
	Catalog                                            []Command
}

// Response combines message content with optional embed and attachment data.
type Response struct {
	Content, Title, Description, URL, ImageURL, ThumbnailURL string
	Attachment                                               string // Filename of a bundled asset under resources/images.
}

// Handle builds a reply for a text command.
func Handle(r Request) (Response, error) {
	switch r.Name {
	case "about":
		return Response{
			Title:        "Ahonbotto DX",
			Description:  "Versão " + version + "\nLicença WTFPL",
			URL:          "https://github.com/sugiruu/ahonbotto-dx",
			ThumbnailURL: r.AvatarURL,
		}, nil
	case "karen":
		return Response{Title: "muu", ImageURL: "attachment://karen.png", Attachment: "karen.png"}, nil
	case "avatar":
		return avatar(r.AvatarURL)
	case "help":
		return help(r.Catalog), nil
	case "usage":
		return usage(r.Argument, r.Catalog), nil
	case "rola":
		return rola(r.InteractionID, r.AuthorID, r.Argument)
	default:
		return Response{}, errors.New("unknown text command")
	}
}

func avatar(raw string) (Response, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return Response{}, errors.New("invalid avatar URL")
	}
	q := u.Query()
	var links []string
	var preview string
	for _, size := range []string{"256", "1024", "2048"} {
		q.Set("size", size)
		u.RawQuery = q.Encode()
		links = append(links, fmt.Sprintf("- Tamanho [%s x %s](%s)", size, size, u))
		if size == "1024" {
			preview = u.String()
		}
	}
	return Response{Description: strings.Join(links, "\n"), ImageURL: preview}, nil
}

func help(catalog []Command) Response {
	var voice, text []string
	for _, cmd := range catalog {
		name := "/" + strings.ToLower(cmd.Name)
		if cmd.Voice {
			voice = append(voice, name)
		} else {
			text = append(text, name)
		}
	}
	list := func(names []string) string {
		if len(names) == 0 {
			return "Nenhum comando"
		}
		slices.Sort(names)
		return strings.Join(names, " ")
	}
	return Response{Content: "Use `/usage <comando>` para saber mais sobre um comando.", Description: "**Comandos de voz**\n" + list(voice) + "\n\n**Comandos de texto**\n" + list(text)}
}

func usage(arg string, catalog []Command) Response {
	name := strings.TrimPrefix(strings.TrimSpace(arg), "/")
	if name == "" {
		return Response{Description: "Informe o nome de um comando."}
	}
	for _, cmd := range catalog {
		if strings.EqualFold(name, cmd.Name) {
			return Response{Title: strings.TrimSpace("/" + strings.ToLower(cmd.Name) + " " + cmd.Usage), Description: cmd.Description}
		}
	}
	return Response{Description: "Comando desconhecido. Use /help para ver a lista de comandos."}
}

// rola quotes the caller’s message above the result, preserving the context
// that Discord displayed automatically for replies to prefix commands.
func rola(id, authorID, message string) (Response, error) {
	if id == "" || strings.Trim(id, "0123456789") != "" {
		return Response{}, errors.New("invalid interaction ID")
	}
	n := 1
	for n < 4 && n < len(id) && id[len(id)-1-n] == id[len(id)-1] {
		n++
	}
	label := [...]string{"Num foi", "Duplos!", "Triplos!", "Quads do deabo!"}[n-1]
	result := label + " (" + id + ")"
	if authorID != "" {
		result = "<@" + authorID + ">, " + result
	}
	if message = strings.TrimSpace(message); message != "" {
		result = "> !rola " + strings.ReplaceAll(message, "\n", "\n> ") + "\n" + result
	}
	return Response{Content: result}, nil
}
