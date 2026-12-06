package passkeystore

import (
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/NookMux/NookMux/internal/common"
	"github.com/NookMux/NookMux/internal/store/db"
	"github.com/NookMux/NookMux/internal/store/user"
	"github.com/NookMux/NookMux/pkg/jsonx"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
	"time"
)

// ErrPasskeyNotFound 表示没有查到 Passkey 凭据，等同 dbstore.ErrNotFound：调用方用
// errors.Is 判定「确实没有」，与查询出错的其它错误区分开。
var ErrPasskeyNotFound = dbstore.ErrNotFound

type PasskeyCredential struct {
	ID              int            `json:"id" gorm:"primaryKey"`
	UserID          int            `json:"user_id" gorm:"index:idx_passkey_credentials_by_user;not null"`
	CredentialID    string         `json:"credential_id" gorm:"type:varchar(512);uniqueIndex;not null"` // base64 encoded
	PublicKey       string         `json:"public_key" gorm:"type:text;not null"`                        // base64 encoded
	DeviceName      string         `json:"device_name" gorm:"type:varchar(255)"`
	AttestationType string         `json:"attestation_type" gorm:"type:varchar(255)"`
	AAGUID          string         `json:"aaguid" gorm:"type:varchar(512)"` // base64 encoded
	SignCount       uint32         `json:"sign_count" gorm:"default:0"`
	CloneWarning    bool           `json:"clone_warning"`
	UserPresent     bool           `json:"user_present"`
	UserVerified    bool           `json:"user_verified"`
	BackupEligible  bool           `json:"backup_eligible"`
	BackupState     bool           `json:"backup_state"`
	Transports      string         `json:"transports" gorm:"type:text"`
	Attachment      string         `json:"attachment" gorm:"type:varchar(32)"`
	LastUsedAt      *time.Time     `json:"last_used_at"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"-" gorm:"index"`
}

func (p *PasskeyCredential) TransportList() []protocol.AuthenticatorTransport {
	if p == nil || strings.TrimSpace(p.Transports) == "" {
		return nil
	}
	var transports []string
	if err := jsonx.Unmarshal([]byte(p.Transports), &transports); err != nil {
		return nil
	}
	result := make([]protocol.AuthenticatorTransport, 0, len(transports))
	for _, transport := range transports {
		result = append(result, protocol.AuthenticatorTransport(transport))
	}
	return result
}

func (p *PasskeyCredential) SetTransports(list []protocol.AuthenticatorTransport) {
	if len(list) == 0 {
		p.Transports = ""
		return
	}
	stringList := make([]string, len(list))
	for i, transport := range list {
		stringList[i] = string(transport)
	}
	encoded, err := jsonx.Marshal(stringList)
	if err != nil {
		return
	}
	p.Transports = string(encoded)
}

func (p *PasskeyCredential) ToWebAuthnCredential() webauthn.Credential {
	flags := webauthn.CredentialFlags{
		UserPresent:    p.UserPresent,
		UserVerified:   p.UserVerified,
		BackupEligible: p.BackupEligible,
		BackupState:    p.BackupState,
	}

	credID, _ := base64.StdEncoding.DecodeString(p.CredentialID)
	pubKey, _ := base64.StdEncoding.DecodeString(p.PublicKey)
	aaguid, _ := base64.StdEncoding.DecodeString(p.AAGUID)

	return webauthn.Credential{
		ID:              credID,
		PublicKey:       pubKey,
		AttestationType: p.AttestationType,
		Transport:       p.TransportList(),
		Flags:           flags,
		Authenticator: webauthn.Authenticator{
			AAGUID:       aaguid,
			SignCount:    p.SignCount,
			CloneWarning: p.CloneWarning,
			Attachment:   protocol.AuthenticatorAttachment(p.Attachment),
		},
	}
}

func NewPasskeyCredentialFromWebAuthn(userID int, credential *webauthn.Credential) *PasskeyCredential {
	if credential == nil {
		return nil
	}
	passkey := &PasskeyCredential{
		UserID:          userID,
		CredentialID:    base64.StdEncoding.EncodeToString(credential.ID),
		PublicKey:       base64.StdEncoding.EncodeToString(credential.PublicKey),
		AttestationType: credential.AttestationType,
		AAGUID:          base64.StdEncoding.EncodeToString(credential.Authenticator.AAGUID),
		SignCount:       credential.Authenticator.SignCount,
		CloneWarning:    credential.Authenticator.CloneWarning,
		UserPresent:     credential.Flags.UserPresent,
		UserVerified:    credential.Flags.UserVerified,
		BackupEligible:  credential.Flags.BackupEligible,
		BackupState:     credential.Flags.BackupState,
		Attachment:      string(credential.Authenticator.Attachment),
	}
	passkey.SetTransports(credential.Transport)
	return passkey
}

func (p *PasskeyCredential) ApplyValidatedCredential(credential *webauthn.Credential) {
	if credential == nil || p == nil {
		return
	}
	p.CredentialID = base64.StdEncoding.EncodeToString(credential.ID)
	p.PublicKey = base64.StdEncoding.EncodeToString(credential.PublicKey)
	p.AttestationType = credential.AttestationType
	p.AAGUID = base64.StdEncoding.EncodeToString(credential.Authenticator.AAGUID)
	p.SignCount = credential.Authenticator.SignCount
	p.CloneWarning = credential.Authenticator.CloneWarning
	p.UserPresent = credential.Flags.UserPresent
	p.UserVerified = credential.Flags.UserVerified
	p.BackupEligible = credential.Flags.BackupEligible
	p.BackupState = credential.Flags.BackupState
	p.Attachment = string(credential.Authenticator.Attachment)
	p.SetTransports(credential.Transport)
}

// GetPasskeyByUserID 返回用户的 Passkey 凭据：用户没有凭据时返回 ErrPasskeyNotFound，
// 查询出错时原样返回数据库错误。
func GetPasskeyByUserID(userID int) (*PasskeyCredential, error) {
	if userID == 0 {
		common.SysLog("GetPasskeyByUserID: empty user ID")
		return nil, ErrPasskeyNotFound
	}
	var credential PasskeyCredential
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).First(&credential).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return nil, ErrPasskeyNotFound
		}
		return nil, err
	}
	return &credential, nil
}

// GetPasskeysByUserID 按最近使用时间从新到旧列出用户的全部 Passkey 凭据，同一时间按登记时间从新到旧；
// 没有使用记录（last_used_at 为空）的凭据排在最后。没有凭据时是空列表，查询出错时原样返回数据库错误。
func GetPasskeysByUserID(userID int) ([]*PasskeyCredential, error) {
	if userID == 0 {
		return nil, fmt.Errorf("无效的用户 ID")
	}
	var credentials []*PasskeyCredential
	err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).
		NullsLast(clause.Column{Name: "last_used_at"}, true).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}).
		Find(&credentials).Error
	if err != nil {
		return nil, err
	}
	return credentials, nil
}

// GetPasskeyByID 按主键返回 Passkey 凭据：没有这个主键时返回 ErrPasskeyNotFound，
// 查询出错时原样返回数据库错误。
func GetPasskeyByID(id int) (*PasskeyCredential, error) {
	if id == 0 {
		return nil, fmt.Errorf("无效的 Passkey ID")
	}
	var credential PasskeyCredential
	if err := dbstore.DB.Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).First(&credential).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			return nil, ErrPasskeyNotFound
		}
		return nil, err
	}
	return &credential, nil
}

// CountPasskeysByUserID 返回用户绑定的 Passkey 凭据条数，查询出错时原样返回数据库错误。
func CountPasskeysByUserID(userID int) (int64, error) {
	if userID == 0 {
		return 0, fmt.Errorf("无效的用户 ID")
	}
	var count int64
	if err := dbstore.DB.Model(&PasskeyCredential{}).Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// GetPasskeyByCredentialID 按凭证 ID 返回 Passkey 凭据：没有登记这个凭证时返回
// ErrPasskeyNotFound，查询出错时原样返回数据库错误。日志只记凭证 ID 的长度，不记凭证 ID 本身。
func GetPasskeyByCredentialID(credentialID []byte) (*PasskeyCredential, error) {
	if len(credentialID) == 0 {
		common.SysLog("GetPasskeyByCredentialID: empty credential ID")
		return nil, ErrPasskeyNotFound
	}

	credIDStr := base64.StdEncoding.EncodeToString(credentialID)
	var credential PasskeyCredential
	if err := dbstore.DB.Where(clause.Eq{Column: clause.Column{Name: "credential_id"}, Value: credIDStr}).First(&credential).Error; err != nil {
		if errors.Is(err, dbstore.ErrNotFound) {
			common.SysLog(fmt.Sprintf("GetPasskeyByCredentialID: passkey not found for credential ID length %d", len(credentialID)))
			return nil, ErrPasskeyNotFound
		}
		return nil, err
	}

	return &credential, nil
}

// CreatePasskeyCredential 登记一条新的 Passkey 凭据，写入出错时返回带原因的数据库错误。
func CreatePasskeyCredential(credential *PasskeyCredential) error {
	if credential == nil {
		return errors.New("Passkey 凭据为空")
	}
	if err := dbstore.DB.Create(credential).Error; err != nil {
		return fmt.Errorf("create passkey credential for user %d: %w", credential.UserID, err)
	}
	return nil
}

// UpdatePasskeyCredential 按主键更新 Passkey 凭据的凭据数据，登记时间沿用库里已有的值。只更新、
// 不重新插入：这条凭据已被删除（用户解绑、管理员重置）时返回带原因的 ErrPasskeyNotFound；写入
// 出错时返回带原因的数据库错误。影响行数为 0 时不直接当作凭据已删除：按实际改动的行数回报影响行数
// 的连接（未带 clientFoundRows 的 MySQL 连接）对新值与原值相同的更新也报 0，所以再按主键查一次。
func UpdatePasskeyCredential(credential *PasskeyCredential) error {
	if credential == nil || credential.ID == 0 {
		return errors.New("无效的 Passkey ID")
	}
	// 按字段名挑出凭据数据的各列：登记时间不在其中，沿用库里已有的值。
	result := dbstore.DB.Model(&PasskeyCredential{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: credential.ID}).
		Select(
			"UserID",
			"CredentialID",
			"PublicKey",
			"DeviceName",
			"AttestationType",
			"AAGUID",
			"SignCount",
			"CloneWarning",
			"UserPresent",
			"UserVerified",
			"BackupEligible",
			"BackupState",
			"Transports",
			"Attachment",
			"LastUsedAt",
		).
		Updates(credential)
	if result.Error != nil {
		return fmt.Errorf("update passkey credential %d: %w", credential.ID, result.Error)
	}
	if result.RowsAffected > 0 {
		return nil
	}
	return requirePasskeyStored(credential.ID)
}

// requirePasskeyStored 按主键确认这条 Passkey 凭据仍在库里：已被删除时返回带原因的 ErrPasskeyNotFound，
// 复查出错时返回带原因的数据库错误。
func requirePasskeyStored(id int) error {
	var count int64
	if err := dbstore.DB.Model(&PasskeyCredential{}).Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Count(&count).Error; err != nil {
		return fmt.Errorf("update passkey credential %d: %w", id, err)
	}
	if count == 0 {
		return fmt.Errorf("update passkey credential %d: %w", id, ErrPasskeyNotFound)
	}
	return nil
}

// DeletePasskeyByID 按主键硬删除 Passkey 凭据，写入出错时返回带原因的数据库错误。
func DeletePasskeyByID(id int) error {
	if id == 0 {
		return errors.New("无效的 Passkey ID")
	}
	if err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.PrimaryColumn, Value: id}).Delete(&PasskeyCredential{}).Error; err != nil {
		return fmt.Errorf("delete passkey credential %d: %w", id, err)
	}
	return nil
}

// DeletePasskeyByUserID 硬删除用户的全部 Passkey 凭据，写入出错时返回带原因的数据库错误。
func DeletePasskeyByUserID(userID int) error {
	if userID == 0 {
		return errors.New("无效的用户 ID")
	}
	if err := dbstore.DB.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Delete(&PasskeyCredential{}).Error; err != nil {
		return fmt.Errorf("delete passkey credentials of user %d: %w", userID, err)
	}
	return nil
}

// DeletePasskeyByUserIDTx 在事务内硬删除用户全部 passkey 凭据，
// 供用户硬删除流程编排调用；写入出错时返回带原因的数据库错误。
func DeletePasskeyByUserIDTx(tx *dbstore.Handle, userID int) error {
	if err := tx.Unscoped().Where(clause.Eq{Column: clause.Column{Name: "user_id"}, Value: userID}).Delete(&PasskeyCredential{}).Error; err != nil {
		return fmt.Errorf("delete passkey credentials of user %d: %w", userID, err)
	}
	return nil
}

// DeletePasskeyByUserIDAndBumpAuthVersion 删除用户的全部 Passkey 凭据并让该用户的既有会话失效：删除凭据与递增
// 凭证版本号在同一个事务里完成，任一步失败整体回滚。不触碰缓存，用户缓存在事务提交之后由调用方失效。
func DeletePasskeyByUserIDAndBumpAuthVersion(userID int) error {
	return dbstore.DB.Transaction(func(tx *dbstore.Handle) error {
		if err := DeletePasskeyByUserIDTx(tx, userID); err != nil {
			return fmt.Errorf("delete passkey by user id failed: %w", err)
		}
		if err := userstore.BumpAuthVersionTx(tx, userID); err != nil {
			return fmt.Errorf("failed to bump auth version after admin resetting passkey: %w", err)
		}
		return nil
	})
}
