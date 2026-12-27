package cmd

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/RPCU/party/internal/follow"
)

const usage = `Usage: party [serve|version]          the server, set with PARTY_* variables
       party link [--server URL]       link this computer to your account
       party follow [options] PARTY    play a party in mpv (its invite link or id)
       party start [LINK]              start a party, print its invite link
       party mine                      your parties, in JSON

follow reads commands on its input (play, pause, next, seek SECONDS, add LINK,
leave) with --json, and says in JSON what happens.`

const official = "https://party.rpcu.io"

func tokenFile() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "rpcu-party", "token"), err
}

// saved is the linked server and its token, one per line. PARTY_TOKEN and
// PARTY_SERVER replace them, for programs that keep the token in a keyring.
func saved() (*follow.Client, error) {
	if t := os.Getenv("PARTY_TOKEN"); t != "" {
		server := os.Getenv("PARTY_SERVER")
		if server == "" {
			server = official
		}
		return &follow.Client{Base: server, Token: t}, nil
	}
	path, err := tokenFile()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	server, token, ok := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if err != nil || !ok {
		return nil, follow.ErrSignIn
	}
	return &follow.Client{Base: server, Token: token}, nil
}

func desktop(command string, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	host, _ := os.Hostname()
	flags := flag.NewFlagSet("party "+command, flag.ContinueOnError)
	server := flags.String("server", official, "RPCU Party's address (link)")
	device := flags.String("device", host, "the name your friends see")
	socket := flags.String("socket", "", "use the mpv behind this socket instead of opening one (follow)")
	source := flags.String("source", "https://www.youtube.com/watch?v=%s", "where mpv finds a video (follow)")
	show := flags.Bool("print", false, "print the token instead of saving it (link)")
	jsonOn := flags.Bool("json", false, "talk JSON on the output, read commands on the input (follow)")
	at := flags.Float64("at", 0, "start from this second (start)")
	play := flags.Bool("play", false, "play at once, without waiting for friends (start)")
	late := flags.Bool("late", false, "with --json, say how far mpv is from the party (follow)")
	volume := flags.Int("volume", -1, "mpv's volume at the start, 0 to 100 (follow)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if command == "link" {
		c := &follow.Client{Base: strings.TrimRight(*server, "/")}
		token, err := c.Link(ctx, "Player on "+*device, func(u string) {
			fmt.Fprintln(os.Stderr, "Open this page to accept:", u)
			_ = exec.CommandContext(ctx, "xdg-open", u).Start()
		})
		if err != nil {
			return err
		}
		if *show {
			fmt.Println(token)
			return nil
		}
		path, err := tokenFile()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Linked.")
		return os.WriteFile(path, []byte(c.Base+"\n"+token+"\n"), 0o600)
	}
	c, err := saved()
	if err != nil {
		return err
	}
	switch command {
	case "mine":
		b, err := c.Me(ctx)
		fmt.Println(string(b))
		return err
	case "start":
		id, err := c.Start(ctx, flags.Args(), *at, *play)
		if err == nil {
			fmt.Println(c.Base + "/p/" + id)
		}
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("which party? Give its invite link")
	}
	id := flags.Arg(0)
	if u, err := url.Parse(id); err == nil && u.Host != "" {
		if u.Scheme+"://"+u.Host != c.Base {
			return fmt.Errorf("this party is on %s, you are linked to %s", u.Host, c.Base)
		}
		id = strings.TrimPrefix(u.Path, "/p/")
	}
	o := follow.Options{Party: id, Device: *device, Socket: *socket, Source: *source}
	if *jsonOn {
		o.Say, o.Commands, o.Late, o.Hide = os.Stdout, lines(os.Stdin), *late, true
	}
	if o.Socket == "" {
		dir, err := os.MkdirTemp("", "party-") // 0700: nobody else drives this mpv
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		o.Socket = filepath.Join(dir, "mpv")
		with := []string{
			"--idle=yes", "--pause", "--keep-open=no", "--resume-playback=no", "--input-ipc-server=" + o.Socket,
			"--title=RPCU Party${?media-title: - ${media-title}}", "--force-window=" + map[bool]string{true: "no", false: "yes"}[o.Hide],
		}
		if *volume >= 0 {
			with = append(with, fmt.Sprintf("--volume=%d", min(*volume, 100)))
		}
		player := exec.CommandContext(ctx, "mpv", with...)
		player.Cancel = func() error { return player.Process.Signal(syscall.SIGTERM) }
		if err := player.Start(); err != nil {
			return fmt.Errorf("mpv: %w", err)
		}
		defer func() { stop(); _ = player.Wait() }()
	}
	return follow.Run(ctx, c, o)
}

func lines(in io.Reader) <-chan string {
	c := make(chan string)
	go func() {
		defer close(c)
		for s := bufio.NewScanner(in); s.Scan(); {
			c <- s.Text()
		}
	}()
	return c
}
