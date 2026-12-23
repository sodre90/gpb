package vault

import "errors"

var (
	ErrNotInitialized     = errors.New("vault is not initialized")
	ErrAlreadyInitialized = errors.New("vault is already initialized")
	ErrVaultHeaderMissing = errors.New("vault header is missing while encrypted vault files or a pinned vault ID exist")
	ErrCorruptExclusions  = errors.New("vault exclusions file is corrupt or missing its key")
	ErrLocked             = errors.New("vault is locked")
	ErrWrongPassphrase    = errors.New("wrong passphrase or recovery key")
	ErrInvalidRecoveryKey = errors.New("invalid recovery key format or checksum")
	ErrVaultIDMismatch    = errors.New("vault ID does not match expected value")
	ErrCorruptVault       = errors.New("vault header is corrupt or invalid")
	ErrCorruptBlob        = errors.New("vault blob is corrupt or failed authentication")
	ErrCorruptIndex       = errors.New("vault index is corrupt or failed authentication")
	ErrItemNotFound       = errors.New("vault item not found")
	ErrAlbumNotFound      = errors.New("vault album not found")
	ErrHeaderMismatch     = errors.New("blob header hash does not match index")
	ErrLockedOut          = errors.New("vault unlock is temporarily locked out")
	ErrUnsupportedImage   = errors.New("unsupported image format for thumbnail")
	ErrImageTooLarge      = errors.New("image dimensions exceed safe thumbnail limit")
	ErrClosed             = errors.New("blob reader is closed")
	ErrInvalidID          = errors.New("invalid vault item ID")
	ErrInvalidKDFParams   = errors.New("KDF parameters are outside safe bounds")
)
