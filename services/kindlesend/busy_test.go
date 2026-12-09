package kindlesend

import (
	"fmt"
	"testing"

	"gopds-api/internal/conversiontest"
	"gopds-api/utils"

	"github.com/stretchr/testify/assert"
)

// The EPUB a send needs is a conversion like any other, and goes through the
// same gate. With the gate full the book is refused, and the refusal reaches
// the send as it was.
func TestEPUBOfIsRefusedWhileTheGateIsFull(t *testing.T) {
	bucketWithOneBook(t, 20*requestDelay)

	conversiontest.HoldDefault(t)
	_, _, err := EPUBOf(1, 1<<20)
	assert.ErrorIs(t, err, utils.ErrConversionBusy)
}

// A book the gate did not admit is busy for Kindle: the reader is asked to
// try again in a minute. It is not a failure of the book, so it is not
// conversion_failed.
func TestBookErrorSaysBusyWhenTheGateIsFull(t *testing.T) {
	err := fmt.Errorf("failed to generate EPUB: %w", utils.ErrConversionBusy)
	assert.Equal(t, CodeBusy, BookError(1, err))
	assert.Equal(t, CodeConversionFailed, BookError(1, fmt.Errorf("failed to generate EPUB: %w", errBroken)))
}

// errBroken is a failure of the book itself.
var errBroken = fmt.Errorf("failed to parse FB2 content")
