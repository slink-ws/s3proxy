// Command s3probe exercises an S3 endpoint the way Mattermost does.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type probe struct {
	client *minio.Client
	bucket string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "s3probe:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("s3probe", flag.ContinueOnError)
	endpoint := fs.String("endpoint", "127.0.0.1:9000", "S3 endpoint (host:port or URL)")
	access := fs.String("access", os.Getenv("S3PROBE_ACCESS_KEY"), "access key")
	secret := fs.String("secret", os.Getenv("S3PROBE_SECRET_KEY"), "secret key")
	bucket := fs.String("bucket", "", "bucket name")
	region := fs.String("region", "", "signing region")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: s3probe -endpoint host:port -access KEY -secret SECRET -bucket NAME <command> [args]

commands:
  bucket-exists
  put [-file path|-] [-content-type type] <key>
  get [-range start-end] [-out path] <key>
  list [prefix]
  copy <src-key> <dst-key>
  remove <key>
`)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 || *bucket == "" || *access == "" || *secret == "" {
		fs.Usage()
		return errors.New("endpoint, access, secret and bucket plus a command are required")
	}

	host, secure := splitEndpoint(*endpoint)
	client, err := minio.New(host, &minio.Options{
		Creds:  credentials.NewStaticV4(*access, *secret, ""),
		Secure: secure,
		Region: *region,
	})
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}
	p := &probe{client: client, bucket: *bucket}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	switch rest[0] {
	case "bucket-exists":
		return p.bucketExists(ctx)
	case "put":
		return p.put(ctx, rest[1:])
	case "get":
		return p.get(ctx, rest[1:])
	case "list":
		return p.list(ctx, rest[1:])
	case "copy":
		return p.copy(ctx, rest[1:])
	case "remove":
		return p.remove(ctx, rest[1:])
	default:
		fs.Usage()
		return fmt.Errorf("unknown command %q", rest[0])
	}
}

func splitEndpoint(endpoint string) (host string, secure bool) {
	switch {
	case strings.HasPrefix(endpoint, "https://"):
		return strings.TrimPrefix(endpoint, "https://"), true
	case strings.HasPrefix(endpoint, "http://"):
		return strings.TrimPrefix(endpoint, "http://"), false
	default:
		return endpoint, false
	}
}

func (p *probe) bucketExists(ctx context.Context) error {
	ok, err := p.client.BucketExists(ctx, p.bucket)
	if err != nil {
		return fmt.Errorf("bucket-exists %s: %w", p.bucket, err)
	}
	fmt.Printf("bucket %s exists: %t\n", p.bucket, ok)
	return nil
}

func (p *probe) put(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("put", flag.ContinueOnError)
	file := fs.String("file", "-", "file to upload, - for stdin")
	contentType := fs.String("content-type", "", "object content type")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return errors.New("usage: put [-file path|-] <key>")
	}
	key := rest[0]

	var (
		reader io.Reader = os.Stdin
		size   int64     = -1
		label            = "stdin"
	)
	if *file != "-" {
		f, err := os.Open(*file)
		if err != nil {
			return fmt.Errorf("open %s: %w", *file, err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return fmt.Errorf("stat %s: %w", *file, err)
		}
		reader, size, label = f, info.Size(), *file
	}

	info, err := p.client.PutObject(ctx, p.bucket, key, reader, size, minio.PutObjectOptions{
		ContentType: *contentType,
	})
	if err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	fmt.Printf("put bucket=%s key=%q source=%s size=%d etag=%s\n", p.bucket, key, label, info.Size, info.ETag)
	return nil
}

func (p *probe) get(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	rangeSpec := fs.String("range", "", "byte range start-end")
	outPath := fs.String("out", "", "write body to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return errors.New("usage: get [-range start-end] [-out path] <key>")
	}
	key := rest[0]

	opts := minio.GetObjectOptions{}
	if *rangeSpec != "" {
		start, end, err := parseRange(*rangeSpec)
		if err != nil {
			return err
		}
		if err := opts.SetRange(start, end); err != nil {
			return fmt.Errorf("range: %w", err)
		}
	}
	object, err := p.client.GetObject(ctx, p.bucket, key, opts)
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	defer object.Close()

	var out io.Writer = os.Stdout
	if *outPath != "" {
		f, err := os.Create(*outPath)
		if err != nil {
			return fmt.Errorf("create %s: %w", *outPath, err)
		}
		defer f.Close()
		out = f
	}
	n, err := io.Copy(out, object)
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	fmt.Fprintf(os.Stderr, "get bucket=%s key=%q bytes=%d\n", p.bucket, key, n)
	return nil
}

func (p *probe) list(ctx context.Context, args []string) error {
	prefix := ""
	if len(args) > 1 {
		return errors.New("usage: list [prefix]")
	}
	if len(args) == 1 {
		prefix = args[0]
	}
	for object := range p.client.ListObjects(ctx, p.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return fmt.Errorf("list %s: %w", p.bucket, object.Err)
		}
		fmt.Printf("%s\t%d\t%s\n", object.Key, object.Size, object.ETag)
	}
	return nil
}

func (p *probe) copy(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: copy <src-key> <dst-key>")
	}
	src, dst := args[0], args[1]
	info, err := p.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: p.bucket, Object: dst},
		minio.CopySrcOptions{Bucket: p.bucket, Object: src},
	)
	if err != nil {
		return fmt.Errorf("copy %s -> %s: %w", src, dst, err)
	}
	fmt.Printf("copy bucket=%s src=%q dst=%q etag=%s\n", p.bucket, src, dst, info.ETag)
	return nil
}

func (p *probe) remove(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: remove <key>")
	}
	key := args[0]
	if err := p.client.RemoveObject(ctx, p.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("remove %s: %w", key, err)
	}
	fmt.Printf("remove bucket=%s key=%q\n", p.bucket, key)
	return nil
}

func parseRange(spec string) (start, end int64, err error) {
	left, right, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, fmt.Errorf("range %q must be start-end", spec)
	}
	start, err = strconv.ParseInt(left, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("range start: %w", err)
	}
	end = 0
	if right != "" {
		end, err = strconv.ParseInt(right, 10, 64)
		if err != nil {
			return 0, 0, fmt.Errorf("range end: %w", err)
		}
	}
	return start, end, nil
}
