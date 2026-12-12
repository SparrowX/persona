package channelroute

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// SendPieces delivers the answer in the pieces the channel can hold and attaches images to the last piece.
func SendPieces(view channel.View, reply channel.SendParams, card proto.ToneCardRef, collectImages func(string) (string, []channel.Blob), send func(map[string]any) error) error {
	text := channel.TrimAnswer(reply.Text)
	var images []channel.Blob
	if view.Capabilities.ImagesOut && (reply.Kind == channel.OutAnswer || reply.Kind == channel.OutPush) {
		text, images = collectImages(text)
	}
	if text == "" && len(images) == 0 {
		return nil
	}
	pieces := channel.Split(text, view.Capabilities.MaxText)
	for index, piece := range pieces {
		ref := reply.Ref
		if len(pieces) > 1 {
			ref = fmt.Sprintf("%s#%d", ref, index)
		}
		params := map[string]any{"channel": view.ID, "ref": ref, "text": piece, "kind": reply.Kind, "reply_to": reply.ReplyTo, "tone_card": card}
		if index == len(pieces)-1 && len(images) > 0 {
			params["images"] = images
		}
		if err := send(params); err != nil {
			return err
		}
	}
	return nil
}
