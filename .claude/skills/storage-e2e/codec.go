// Command codec encodes a storage create_meme request and decodes a storage
// job result, as base64 protobuf for kafkactl. Built by build-codec.sh; not
// part of any module.
//
//	codec encode <jobId> <accountId> <inputS3Path> [image|video]
//	codec decode <base64 StorageJobResultEvent>
package main

import (
	"encoding/base64"
	"fmt"
	"os"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"google.golang.org/protobuf/proto"
)

func main() {
	if len(os.Args) < 3 {
		fail("usage: codec encode <jobId> <accountId> <inputS3Path> [image|video] | codec decode <base64>")
	}
	switch os.Args[1] {
	case "encode":
		if len(os.Args) < 5 {
			fail("usage: codec encode <jobId> <accountId> <inputS3Path> [image|video]")
		}
		media := v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE
		if len(os.Args) > 5 && os.Args[5] == "video" {
			media = v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO
		}
		b, err := proto.Marshal(&v1.StorageJobRequestEvent{
			JobId:     os.Args[2],
			AccountId: os.Args[3],
			Request: &v1.StorageJobRequestEvent_CreateMeme{CreateMeme: &v1.CreateMeme{
				MediaType:   media,
				InputS3Path: os.Args[4],
			}},
		})
		if err != nil {
			fail(err.Error())
		}
		fmt.Print(base64.StdEncoding.EncodeToString(b))
	case "decode":
		b, err := base64.StdEncoding.DecodeString(os.Args[2])
		if err != nil {
			fail(err.Error())
		}
		var ev v1.StorageJobResultEvent
		if err := proto.Unmarshal(b, &ev); err != nil {
			fail(err.Error())
		}
		fmt.Println(ev.String())
	default:
		fail("unknown command " + os.Args[1])
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}
