package uploadstore

import (
	"bytes"
	"context"
	"testing"
)

func TestReviewerPublisherPreservesExistingArchive(t *testing.T) {
	pub, _, server := newPublisher(t)
	first, err := PackArchive(packedID, []byte("<FictionBook>first library copy</FictionBook>"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := PackArchive(packedID, []byte("<FictionBook>replacement</FictionBook>"))
	if err != nil {
		t.Fatal(err)
	}
	err = pub.Publish(context.Background(), packedID, first, sha(first))
	if err != nil {
		t.Fatal(err)
	}
	err = pub.Publish(context.Background(), packedID, second, sha(second))
	stored, _, _ := server.Object(pub.Key(packedID))
	if err == nil || !bytes.Equal(stored, first) || len(server.Writes()) != 1 {
		t.Fatalf("existing archive replaced: err=%v first=%x second=%x stored=%x PUTs=%d",
			err, sha(first), sha(second), sha(stored), len(server.Writes()))
	}
}
