// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package accounts

/*
#cgo LDFLAGS: -lcrypt

#include <unistd.h>
#include <crypt.h>
#include <stdlib.h>

#include <shadow.h>
typedef struct spwd cspwd;
*/
import "C"
import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	dbus "github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/dde-api/lang_info"
	"github.com/linuxdeepin/dde-daemon/accounts1/users"
	"github.com/linuxdeepin/dde-daemon/common/sessionmsg"
	authenticate "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.authenticate1"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/gdkpixbuf"
	"github.com/linuxdeepin/go-lib/imgutil"
	"github.com/linuxdeepin/go-lib/strv"
	dutils "github.com/linuxdeepin/go-lib/utils"
	"golang.org/x/sys/unix"
	"golang.org/x/xerrors"
)

const (
	userDBusPathPrefix = "/org/deepin/dde/Accounts1/User"
	userDBusInterface  = "org.deepin.dde.Accounts1.User"
	controlCenter      = "dde-control-center"
	resetPasswordDia   = "reset-password-dialog"
)

func (*User) GetInterfaceName() string {
	return userDBusInterface
}

func (u *User) SetFullName(sender dbus.Sender, name string) *dbus.Error {
	logger.Debugf("[SetFullName] new name: %q", name)

	err := u.checkAuth(sender, false, "")
	if err != nil {
		logger.Debug("[SetFullName] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.FullName != name {
		if err := users.ModifyFullName(name, u.UserName); err != nil {
			logger.Warning("DoAction: modify full name failed:", err)
			return dbusutil.ToError(err)
		}

		u.FullName = name
		_ = u.emitPropChangedFullName(name)
	}

	return nil
}

func (u *User) SetShell(sender dbus.Sender, shell string) *dbus.Error {
	logger.Debug("[SetShell] new shell:", shell)

	err := u.checkAuth(sender, false, "")
	if err != nil {
		logger.Debug("[SetShell] access denied:", err)
		return dbusutil.ToError(err)
	}

	shells := getAvailableShells("/etc/shells")
	if len(shells) == 0 {
		err := fmt.Errorf("no available shell found")
		logger.Error("[SetShell] failed:", err)
		return dbusutil.ToError(err)
	}

	if !strv.Strv(shells).Contains(shell) {
		err := fmt.Errorf("not found the shell: %s", shell)
		logger.Warning("[SetShell] failed:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Shell != shell {
		if err := users.ModifyShell(shell, u.UserName); err != nil {
			logger.Warning("DoAction: modify shell failed:", err)
			return dbusutil.ToError(err)
		}
		u.Shell = shell
		_ = u.emitPropChangedShell(shell)
	}

	return nil
}

func (u *User) SetPassword(sender dbus.Sender, password string) *dbus.Error {
	logger.Debug("[SetPassword] start ...")

	// set password from UnionID
	if password == "" {
		return nil
	}

	err := u.checkAuth(sender, false, polkitActionUserAdministration)
	if err != nil {
		logger.Debug("[SetPassword] access denied:", err)
		return dbusutil.ToError(err)
	}

	var count = 10
	for {
		_, err := users.GetShadowInfo(u.UserName)

		if err == nil {
			break
		}
		count--
		if count == 0 {
			return dbusutil.ToError(err)
		}
		time.Sleep(time.Second)
	}

	if err := users.ModifyPasswd(password, u.UserName); err != nil {
		logger.Warning("DoAction: modify password failed:", err)
		return dbusutil.ToError(err)
	}

	err = removeLoginKeyring(u)
	if err != nil {
		logger.Warningf("DoAction: remove login keyring failed: %v", err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Locked {
		if err := users.LockedUser(false, u.UserName); err != nil {
			logger.Warning("DoAction: unlock user failed:", err)
			return dbusutil.ToError(err)
		}
		u.Locked = false
		_ = u.emitPropChangedLocked(false)
	}
	return nil
}

func (u *User) SetMaxPasswordAge(sender dbus.Sender, nDays int32) *dbus.Error {
	err := u.checkAuth(sender, false, "")
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	err = users.ModifyMaxPasswordAge(u.UserName, int(nDays))
	if err != nil {
		logger.Warning("failed to set max password age:", err)
		return dbusutil.ToError(err)
	}

	today := time.Now().Format("2006-01-02")
	err = users.ModifyPasswordLastChange(u.UserName, today)
	if err != nil {
		logger.Warning("failed to set password last change date:", err)
		return dbusutil.ToError(err)
	}

	return nil
}

func (u *User) IsPasswordExpired() (bool, *dbus.Error) {
	// LDAP 域用户密码由域服务器控制，系统不去做密码过期检测
	if users.IsLDAPDomainUserID(u.Uid) {
		return false, nil
	}

	v, err := users.IsPasswordExpired(u.UserName)
	return v, dbusutil.ToError(err)
}

func (u *User) SetLocked(sender dbus.Sender, locked bool) *dbus.Error {
	logger.Debug("[SetLocked] locked:", locked)

	err := u.checkAuth(sender, false, polkitActionUserAdministration)
	if err != nil {
		logger.Debug("[SetLocked] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Locked != locked {
		if err := users.LockedUser(locked, u.UserName); err != nil {
			logger.Warning("DoAction: locked user failed:", err)
			return dbusutil.ToError(err)
		}

		u.Locked = locked
		_ = u.emitPropChangedLocked(locked)

		if locked && u.AutomaticLogin {
			if err := users.SetAutoLoginUser("", ""); err != nil {
				logger.Warning("failed to clear auto login user:", err)
				return dbusutil.ToError(err)
			}
			u.AutomaticLogin = false
			_ = u.emitPropChangedAutomaticLogin(false)
		}
	}
	return nil
}

func (u *User) AddGroup(sender dbus.Sender, group string) *dbus.Error {
	logger.Debugf("add group %s for %s", group, u.UserName)
	err := u.checkAuth(sender, false, polkitActionUserAdministration)
	if err != nil {
		logger.Debug("[AddGroup] access denied:", err)
		return dbusutil.ToError(err)
	}

	err = users.AddGroupForUser(group, u.UserName)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) DeleteGroup(sender dbus.Sender, group string) *dbus.Error {
	logger.Debugf("delete group %s for %s", group, u.UserName)
	err := u.checkAuth(sender, false, polkitActionUserAdministration)
	if err != nil {
		logger.Debug("[DeleteGroup] access denied:", err)
		return dbusutil.ToError(err)
	}

	err = users.DeleteGroupForUser(group, u.UserName)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetGroups(sender dbus.Sender, groups []string) *dbus.Error {
	logger.Debugf("set groups %v for %s", groups, u.UserName)
	err := u.checkAuth(sender, false, polkitActionUserAdministration)
	if err != nil {
		logger.Debug("[SetGroups] access denied:", err)
		return dbusutil.ToError(err)
	}

	err = users.SetGroupsForUser(groups, u.UserName)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetAutomaticLogin(sender dbus.Sender, enabled bool) *dbus.Error {
	logger.Debug("[SetAutomaticLogin] enable:", enabled)

	err := u.checkAuthAutoLogin(sender, enabled)
	if err != nil {
		logger.Debug("[SetAutomaticLogin] access denied:", err)
		return dbusutil.ToError(err)
	}

	return u.setAutomaticLogin(enabled)
}

// 设置用户是否快速登录
func (u *User) SetQuickLogin(sender dbus.Sender, enabled bool) *dbus.Error {
	logger.Infof("DBus call SetQuickLogin sender %v, enabled %t", sender, enabled)

	// 验证调用者权限
	err := u.checkAuthQuickLogin(sender, enabled)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	return u.setQuickLogin(enabled)
}

func (u *User) EnableNoPasswdLogin(sender dbus.Sender, enabled bool) *dbus.Error {
	logger.Debug("[EnableNoPasswdLogin] enabled:", enabled)

	err := u.checkAuthNoPasswdLogin(sender, enabled)
	if err != nil {
		logger.Debug("[EnableNoPasswdLogin] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Locked {
		return dbusutil.ToError(fmt.Errorf("user %s has been locked", u.UserName))
	}

	if u.NoPasswdLogin == enabled {
		return nil
	}

	if err := users.EnableNoPasswdLogin(u.UserName, enabled); err != nil {
		logger.Warning("DoAction: enable no password login failed:", err)
		return dbusutil.ToError(err)
	}

	u.NoPasswdLogin = enabled
	_ = u.emitPropChangedNoPasswdLogin(enabled)
	return nil
}

func (v *User) setLocale(value string) {
	value = strings.Trim(value, "\"'")
	if v.Locale != value {
		v.Locale = value
	}
}

func (u *User) SetLocale(sender dbus.Sender, locale string) *dbus.Error {
	logger.Debug("[SetLocale] locale:", locale)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetLocale] access denied:", err)
		return dbusutil.ToError(err)
	}

	if !lang_info.IsSupportedLocale(locale) {
		err := fmt.Errorf("invalid locale %q", locale)
		logger.Debug("[SetLocale]", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Locale == locale {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyLocale, locale)
	if err != nil {
		return dbusutil.ToError(err)
	}
	u.setLocale(locale)
	_ = u.emitPropChangedLocale(locale)
	return nil
}

func (u *User) SetLayout(sender dbus.Sender, layout string) *dbus.Error {
	logger.Debug("[SetLayout] new layout:", layout)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetLayout] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.Layout == layout {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyLayout, layout)
	if err != nil {
		return dbusutil.ToError(err)
	}
	u.Layout = layout
	_ = u.emitPropChangedLayout(layout)
	return nil
}

func (u *User) SetIconFile(sender dbus.Sender, iconURI string) *dbus.Error {
	logger.Debug("[SetIconFile] new icon:", iconURI)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetIconFile] access denied:", err)
		return dbusutil.ToError(err)
	}

	iconURI = dutils.EncodeURI(iconURI, dutils.SCHEME_FILE)
	iconFile := dutils.DecodeURI(iconURI)

	// check if file exist
	_, err = os.Stat(iconFile)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	// 找到要移除的原始用户头像
	var oldIconPath string
	for _, icon := range u.customIconList {
		if strings.Contains(icon, path.Base(iconURI)) {
			oldIconPath = icon
			break
		}
	}

	// if iconURI not in iconList, need to create temp icon file
	if !isStrInArray(iconURI, u.IconList) {
		// copy file to temp file, update icon file
		iconFile, err = copyTempIconFile(iconFile, u.UserName)
		if err != nil {
			logger.Warningf("copy temp file failed, err: %v", err)
			return dbusutil.ToError(err)
		}
		// remove file
		defer func() {
			err := os.Remove(iconFile)
			if err != nil {
				logger.Warningf("remove temp file failed, err: %v", err)
				return
			}
		}()
		// if temp icon file is create, update icon URI
		iconURI = dutils.EncodeURI(iconFile, dutils.SCHEME_FILE)
	}

	if !gdkpixbuf.IsSupportedImage(iconFile) {
		err := fmt.Errorf("%q is not a image file", iconFile)
		logger.Debug(err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if u.IconFile == iconURI {
		return nil
	}

	newIconURI, added, err := u.setIconFile(iconURI, len(oldIconPath) > 0)
	if err != nil {
		logger.Warning("Set icon failed:", err)
		return dbusutil.ToError(err)
	}

	if added {
		// newIconURI should be custom icon if added is true
		err = u.writeUserConfigWithChanges([]configChange{
			{confKeyCustomIcon, newIconURI},
			{confKeyIcon, newIconURI},
		})

		if err != nil {
			return dbusutil.ToError(err)
		}

		// remove old custom icon
		if oldIconPath != "" {
			logger.Debugf("remove old custom icon %q", u.customIcon)
			err := os.Remove(dutils.DecodeURI(oldIconPath))
			if err != nil {
				logger.Warning(err)
			}
		}

		// 默认的icon如果不是default.png的情况下，会被设置为customIcon,会被误删,
		// 为规避已经设置为customIcon的历史版本,判断如果是icons目录下的数据,就不删除
		needRemove := func(uri string) bool {
			if uri == "" {
				return true
			}
			fPath := dutils.DecodeURI(u.customIcon)
			return filepath.Dir(fPath) != "/var/lib/AccountsService/icons"
		}
		// remove old custom icon
		if needRemove(u.customIcon) {
			logger.Debugf("remove old custom icon %q", u.customIcon)
			err := os.Remove(dutils.DecodeURI(u.customIcon))
			if err != nil {
				logger.Warning(err)
			}
		}
		u.customIcon = newIconURI
		u.customIconList = append(u.customIconList, newIconURI)
		u.updateIconList()
	} else {
		err = u.writeUserConfigWithChange(confKeyIcon, newIconURI)
		if err != nil {
			return dbusutil.ToError(err)
		}
	}

	u.IconFile = newIconURI
	_ = u.emitPropChangedIconFile(newIconURI)
	return nil
}

// 只能删除不是用户当前图标的自定义图标
func (u *User) DeleteIconFile(sender dbus.Sender, icon string) *dbus.Error {
	logger.Debug("[DeleteIconFile] icon:", icon)

	dir, err := filepath.Abs(filepath.Dir(icon))
	if err != nil || dir != userCustomIconsDir {
		return dbusutil.ToError(fmt.Errorf("%s is not in %s", icon, userCustomIconsDir))
	}

	base := filepath.Base(icon)
	if !strings.HasPrefix(base, u.UserName) {
		return dbusutil.ToError(fmt.Errorf("%s is not belong to %s", icon, u.UserName))
	}

	err = u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[DeleteIconFile] access denied:", err)
		return dbusutil.ToError(err)
	}

	icon = dutils.EncodeURI(icon, dutils.SCHEME_FILE)
	if !u.IsIconDeletable(icon) {
		err := errors.New("this icon is not allowed to be deleted")
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	iconPath := dutils.DecodeURI(icon)
	if err := os.Remove(iconPath); err != nil {
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	// set custom icon to empty
	err = u.writeUserConfigWithChange(confKeyCustomIcon, "")
	if err != nil {
		return dbusutil.ToError(err)
	}
	u.customIcon = ""
	u.updateIconList()
	return nil
}

func (u *User) EnableWechatAuth(sender dbus.Sender, value bool) *dbus.Error {
	logger.Infof("DBus call EnableWechatAuth sender %v, enabled %t", sender, value)
	// 验证调用者权限
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[EnableWechatAuth] access denied:", err)
		return dbusutil.ToError(err)
	}
	return u.enableWechatAuth(value)
}
func (u *User) UpdateWechatAuthState() *dbus.Error {
	logger.Infof("DBus call UpdateWechatAuthState")
	// 通过synchelper检查本地账户是否有绑定的UOS ID
	syncObj := u.service.Conn().Object("com.deepin.sync.Helper", "/com/deepin/sync/Helper")
	var uosid string
	err := syncObj.Call("com.deepin.sync.Helper.UOSID", 0).Store(&uosid)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}
	var ubid string
	err = syncObj.Call("com.deepin.sync.Helper.LocalBindCheck", 0, uosid, u.UUID).Store(&ubid)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}
	var isBindWechat bool
	var wechatNickName string
	err = syncObj.Call("com.deepin.sync.Helper.LocalBindCheckWechat", 0, uosid, u.UUID).Store(&isBindWechat, &wechatNickName)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}
	logger.Infof("DBus call UpdateWechatAuthState ubid %v, wechatNickName %v", ubid, wechatNickName)
	if (ubid == "" || !isBindWechat) && u.WechatAuthEnabled {
		return u.enableWechatAuth(false)
	}

	return nil
}

func (u *User) enableWechatAuth(value bool) *dbus.Error {
	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.WechatAuthEnabled {
		return nil
	}

	err := u.writeUserConfigWithChange(confKeyWechatAuthEnabled, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.setPropWechatAuthEnabled(value)
	return nil
}

func (u *User) SetDesktopBackgrounds(sender dbus.Sender, val []string) *dbus.Error {
	logger.Debugf("[SetDesktopBackgrounds] val: %#v", val)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetDesktopBackgrounds] access denied:", err)
		return dbusutil.ToError(err)
	}

	if len(val) == 0 {
		return dbusutil.ToError(errors.New("val is empty"))
	}

	var newVal = make([]string, len(val))
	for idx, file := range val {
		newVal[idx] = dutils.EncodeURI(file, dutils.SCHEME_FILE)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if strv.Strv(u.DesktopBackgrounds).Equal(newVal) {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyDesktopBackgrounds, newVal)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.DesktopBackgrounds = newVal
	_ = u.emitPropChangedDesktopBackgrounds(newVal)
	return nil
}

// 记录当前工作区，登录时前端从记录文件中获取当前工作区以及相应的桌面背景
func (u *User) SetCurrentWorkspace(sender dbus.Sender, currentWorkspace int32) *dbus.Error {
	logger.Debug("[SetCurrentWorkspace] currentWorkspace", currentWorkspace)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetCurrentWorkspace] access denied:", err)
		return dbusutil.ToError(err)
	}

	if currentWorkspace <= 0 {
		return dbusutil.ToError(errors.New("currentWorkspace is err"))
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if currentWorkspace == u.Workspace {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyWorkspace, currentWorkspace)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.Workspace = currentWorkspace
	_ = u.emitPropChangedWorkspace(currentWorkspace)
	return nil
}

func (u *User) SetGreeterBackground(sender dbus.Sender, bg string) *dbus.Error {
	logger.Debug("[SetGreeterBackground] new background:", bg)
	if dutils.IsFileExist("/var/lib/deepin/permission-manager/wallpaper_locked") {
		_ = sessionmsg.SendMessage(sessionmsg.NewMessage(true, &sessionmsg.BodyNotify{
			Icon: "preferences-system",
			Body: &sessionmsg.LocalizeStr{
				Format: Tr("This system wallpaper is locked. Please contact your admin."),
				Args:   []string{},
			},
			ExpireTimeout: -1,
		}))
		return dbusutil.ToError(errors.New("do not have permission to change greeter background"))
	}
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetGreeterBackground] access denied:", err)
		return dbusutil.ToError(err)
	}

	bg = dutils.EncodeURI(bg, dutils.SCHEME_FILE)

	if !isBackgroundValid(bg) {
		err := ErrInvalidBackground{bg}
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer func() {
		u.PropsMu.Unlock()
		genGaussianBlur(bg)
	}()

	if u.GreeterBackground == bg {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyGreeterBackground, bg)
	if err != nil {
		return dbusutil.ToError(err)
	}
	u.GreeterBackground = bg
	_ = u.emitPropChangedGreeterBackground(bg)
	return nil
}

func (u *User) SetHistoryLayout(sender dbus.Sender, list []string) *dbus.Error {
	logger.Debug("[SetHistoryLayout] new history layout:", list)

	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetHistoryLayout] access denied:", err)
		return dbusutil.ToError(err)
	}

	// TODO: check layout list whether validity

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if isStrvEqual(u.HistoryLayout, list) {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyHistoryLayout, list)
	if err != nil {
		return dbusutil.ToError(err)
	}
	u.HistoryLayout = list
	_ = u.emitPropChangedHistoryLayout(list)
	return nil
}

func (u *User) SetFaceAutoUnlock(sender dbus.Sender, value bool) *dbus.Error {
	if err := u.checkAuth(sender, true, ""); err != nil {
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()
	if u.faceAutoUnlockConfigured && u.FaceAutoUnlock == value {
		return nil
	}
	if err := u.writeUserConfigWithChange(confKeyFaceAutoUnlock, value); err != nil {
		return dbusutil.ToError(err)
	}
	u.faceAutoUnlockConfigured = true
	u.setPropFaceAutoUnlock(value)
	return nil
}

func (u *User) SetUse24HourFormat(sender dbus.Sender, value bool) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetUse24HourFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.Use24HourFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyUse24HourFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.Use24HourFormat = value
	err = u.emitPropChangedUse24HourFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) IsIconDeletable(iconURI string) bool {
	u.PropsMu.RLock()
	defer u.PropsMu.RUnlock()

	if iconURI != u.IconFile && iconURI == u.customIcon {
		// iconURI is custom icon, and not current icon
		return true
	}
	return true
}

// 获取当前头像的大图标
func (u *User) GetLargeIcon() string {
	u.PropsMu.RLock()
	baseName := path.Base(u.IconFile)
	dir := path.Dir(dutils.DecodeURI(u.IconFile))
	u.PropsMu.RUnlock()

	filename := path.Join(dir, "bigger", baseName)
	if !dutils.IsFileExist(filename) {
		return ""
	}

	return dutils.EncodeURI(filename, dutils.SCHEME_FILE)
}

var supportedFormats = strv.Strv([]string{"gif", "jpeg", "png", "bmp", "tiff"})

func isBackgroundValid(file string) bool {
	file = dutils.DecodeURI(file)
	format, err := imgutil.SniffFormat(file)
	if err != nil {
		return false
	}

	if supportedFormats.Contains(format) {
		return true
	}
	return false
}

type ErrInvalidBackground struct {
	FileName string
}

func (err ErrInvalidBackground) Error() string {
	return fmt.Sprintf("%q is not a valid background file", err.FileName)
}

// copy file to root dir
func copyTempIconFile(src string, username string) (string, error) {
	// make dde-daemon dir
	daemonDir := "/var/cache/deepin/dde-daemon"
	err := os.MkdirAll(daemonDir, 0644)
	if err != nil {
		logger.Warningf("make dir failed, err: %v", err)
		return "", err
	}
	// make image dir
	imageDir := filepath.Join(daemonDir, "icon")
	// make dir, only superuser can write and writer
	err = os.MkdirAll(imageDir, 0600)
	if err != nil {
		logger.Warningf("make dir failed, err: %v", err)
		return "", err
	}
	// create target file path
	ns := time.Now().UnixNano()
	base := username + "-" + strconv.FormatInt(ns, 36)
	file := filepath.Join(imageDir, base)
	// copy file
	err = dutils.CopyFile(src, file)
	if err != nil {
		logger.Warningf("copy file failed, err: %v", err)
		return "", err
	}
	return file, nil
}

func (u *User) SetWeekdayFormat(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetWeekdayFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.WeekdayFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyWeekdayFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.WeekdayFormat = value
	err = u.emitPropChangedWeekdayFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetShortDateFormat(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetShortDateFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.ShortDateFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyShortDateFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.ShortDateFormat = value
	err = u.emitPropChangedShortDateFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetLongDateFormat(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetLongDateFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.LongDateFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyLongDateFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.LongDateFormat = value
	err = u.emitPropChangedLongDateFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetShortTimeFormat(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetShortTimeFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.ShortTimeFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyShortTimeFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.ShortTimeFormat = value
	err = u.emitPropChangedShortTimeFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetLongTimeFormat(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetLongTimeFormat] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.LongTimeFormat {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyLongTimeFormat, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.LongTimeFormat = value
	err = u.emitPropChangedLongTimeFormat(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) SetWeekBegins(sender dbus.Sender, value int32) *dbus.Error {
	err := u.checkAuth(sender, true, "")
	if err != nil {
		logger.Debug("[SetWeekBegins] access denied:", err)
		return dbusutil.ToError(err)
	}

	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	if value == u.WeekBegins {
		return nil
	}

	err = u.writeUserConfigWithChange(confKeyWeekBegins, value)
	if err != nil {
		return dbusutil.ToError(err)
	}

	u.WeekBegins = value
	err = u.emitPropChangedWeekBegins(value)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

type ExpiredStatus int

const (
	expiredStatusNormal ExpiredStatus = iota
	expiredStatusExpiredSoon
	expiredStatusExpiredAlready
)

const secondsPerDay = 60 * 60 * 24

func (u *User) PasswordExpiredInfo() (expiredStatus ExpiredStatus, dayLeft int64, busErr *dbus.Error) {
	var pw *C.cspwd
	pw = C.getspnam(C.CString(u.UserName))
	if pw == nil {
		return expiredStatusNormal, 0, dbusutil.ToError(fmt.Errorf("get passwd for %s failed", u.UserName))
	}

	var spMax = int64(pw.sp_max)
	var spWarn = int64(pw.sp_warn)
	var spLastChg = int64(pw.sp_lstchg)

	if spLastChg == 0 {
		// expired
		return expiredStatusExpiredAlready, 0, nil
	}
	if spMax == -1 {
		// never expired
		return expiredStatusNormal, -1, nil
	}

	// pam_unix/passverify.c
	curDays := time.Now().Unix() / secondsPerDay
	daysLeft := spLastChg + spMax - curDays

	// daysLeft < 0时为已经过期，等于0时即当天过期时按1天算，因此大于等于0时需要加1天
	if daysLeft < 0 {
		return expiredStatusExpiredAlready, daysLeft, nil
	} else if spWarn > daysLeft {
		return expiredStatusExpiredSoon, daysLeft + 1, nil
	}
	return expiredStatusNormal, daysLeft + 1, nil
}

func (u *User) SetPasswordHint(sender dbus.Sender, hint string) (busErr *dbus.Error) {
	// The hint belongs to a single account but the object path is public, so
	// without this check any local user could rewrite someone else's hint.
	// The owner passes without a prompt; other callers need the
	// user-administration action, which the polkit rule grants to the
	// greeter's lightdm user in an active session.
	err := u.checkAuth(sender, true, polkitActionChangeOwnData)
	if err != nil {
		logger.Warningf("SetPasswordHint denied for %v: %v", sender, err)
		return dbusutil.ToError(err)
	}

	err = validatePasswordHint(hint)
	if err != nil {
		return dbusutil.ToError(err)
	}

	// Hold PropsMu across the config write and the exported property update.
	// writeUserConfigWithChanges snapshots other in-memory fields (for example
	// Layout), so releasing the config-file lock before updating PasswordHint
	// could let SetLayout persist a stale layout or leave the file and the
	// D-Bus property describing different values.
	u.PropsMu.Lock()
	defer u.PropsMu.Unlock()

	encodeHint := base64.StdEncoding.EncodeToString([]byte(hint))
	err = u.writeUserConfigWithChange(confKeyPasswordHint, encodeHint)
	if err == nil {
		u.setPropPasswordHint(hint)
	}
	return dbusutil.ToError(err)
}

// GetReminderInfo returns login statistics and shadow ageing fields for this
// account. It exposes when the account last logged in, from where, and how
// many failed attempts there were, so it must not be readable by every local
// user: the owner passes without a prompt, other callers need the
// user-administration action.
func (u *User) GetReminderInfo(sender dbus.Sender) (info LoginReminderInfo, dbusErr *dbus.Error) {
	err := u.checkAuth(sender, true, polkitActionChangeOwnData)
	if err != nil {
		logger.Warningf("GetReminderInfo denied for %v: %v", sender, err)
		return info, dbusutil.ToError(err)
	}
	return getLoginReminderInfo(u.UserName), nil
}

/* secret question */
// #nosec G101
const secretQuestionDirectory = "/var/lib/dde-daemon/secret-question/"

// prepareSecretQuestionsStore makes the on-disk store private to the daemon.
// Older versions created it with 0777, which let any local user plant files
// under it, so the mode is fixed up even when the directory already exists.
func prepareSecretQuestionsStore() error {
	err := os.MkdirAll(secretQuestionDirectory, 0700)
	if err != nil {
		return err
	}

	return os.Chmod(secretQuestionDirectory, 0700)
}

// openSecretQuestionsFile opens the stored file for username. The daemon runs
// as root, so an entry planted by another user must never be trusted: the file
// is opened without following symlinks and without blocking on a FIFO, then
// checked to be a regular, single-link file owned by the daemon itself.
func openSecretQuestionsFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	info, err := file.Stat()
	if err != nil {
		file.Close()

		return nil, err
	}

	if !info.Mode().IsRegular() {
		file.Close()

		return nil, xerrors.Errorf("secret question store %q is not a regular file", path)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		file.Close()

		return nil, xerrors.Errorf("cannot stat secret question store %q", path)
	}

	if stat.Nlink != 1 {
		file.Close()

		return nil, xerrors.Errorf("secret question store %q has %d links", path, stat.Nlink)
	}

	if stat.Uid != uint32(os.Geteuid()) {
		file.Close()

		return nil, xerrors.Errorf("secret question store %q is owned by uid %d", path, stat.Uid)
	}

	return file, nil
}

const secretQuestionCount = 3

type secretQuestion struct {
	id   int
	salt string
}

// loadSecretQuestions reads the complete secret-question store for username.
// A missing store means the account has not configured secret questions; any
// other malformed content is an error so callers fail closed.
func loadSecretQuestions(dir, username string) ([]secretQuestion, error) {
	path := filepath.Join(dir, username)

	file, err := openSecretQuestionsFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	questions := make([]secretQuestion, 0, secretQuestionCount)
	seen := make(map[int]struct{}, secretQuestionCount)
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if line == "" {
				return nil, xerrors.New("empty line in secret question store")
			}

			item := strings.SplitN(line, ":", 2)
			if len(item) != 2 {
				return nil, xerrors.New("wrong format")
			}

			id, err := strconv.Atoi(item[0])
			if err != nil {
				return nil, err
			}
			if id <= 0 || item[1] == "" {
				return nil, xerrors.New("invalid secret question entry")
			}
			if _, ok := seen[id]; ok {
				return nil, xerrors.Errorf("duplicate secret question id %d", id)
			}
			seen[id] = struct{}{}

			questions = append(questions, secretQuestion{id: id, salt: item[1]})
		}

		if readErr != nil {
			if readErr == io.EOF {
				break
			}

			return nil, readErr
		}
	}

	if len(questions) == 0 {
		return nil, xerrors.New("no secret questions stored")
	}

	return questions, nil
}

// verifySecretAnswers checks every stored question. It fails closed when the
// store does not contain the expected number of questions, so an empty or
// truncated store can never be mistaken for a successful verification.
func verifySecretAnswers(questions []secretQuestion, answers map[int]string) ([]int, error) {
	if len(questions) != secretQuestionCount {
		return nil, xerrors.Errorf("secret question store contains %d questions, expected %d",
			len(questions), secretQuestionCount)
	}

	var failed []int
	for _, question := range questions {
		answer, ok := answers[question.id]
		if !ok || len(answer) == 0 {
			failed = append(failed, question.id)
			continue
		}

		answerCStr := C.CString(answer)
		defer C.free(unsafe.Pointer(answerCStr))

		saltCStr := C.CString(question.salt)
		defer C.free(unsafe.Pointer(saltCStr))

		data := C.struct_crypt_data{}
		data.initialized = 0

		// salt 格式：$类型$salt&encrypted，无需去除 encrypted
		res := C.crypt_r(answerCStr, saltCStr, &data)
		if res == nil {
			return nil, fmt.Errorf("encrypt failed")
		}

		resStr := C.GoString(res)
		if resStr != question.salt {
			failed = append(failed, question.id)
		}
	}

	return failed, nil
}

// writeSecretQuestions replaces the stored questions for username. The content
// is written to a temporary file and renamed into place, so an interrupted
// write can never leave a truncated store behind and a symlink planted in the
// store is replaced instead of followed.
func writeSecretQuestions(dir, username string, content []byte) error {
	err := os.MkdirAll(dir, 0700)
	if err != nil {
		return err
	}

	path := filepath.Join(dir, username)

	file, err := os.CreateTemp(dir, ".secret-question-*")
	if err != nil {
		return err
	}
	tmpPath := file.Name()
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	err = file.Chmod(0600)
	if err != nil {
		file.Close()

		return err
	}

	_, err = file.Write(content)
	if err != nil {
		file.Close()

		return err
	}

	err = file.Close()
	if err != nil {
		return err
	}

	err = os.Rename(tmpPath, path)
	if err != nil {
		return err
	}
	tmpPath = ""

	return nil
}

func (u *User) GetSecretQuestions(sender dbus.Sender) (list []int, err *dbus.Error) {
	if err := u.checkAuth(sender, true, polkitActionChangeOwnData); err != nil {
		return nil, dbusutil.ToError(err)
	}

	if err := prepareSecretQuestionsStore(); err != nil {
		logger.Warningf("failed to secure secret question store: %v", err)
	}

	questions, loadErr := loadSecretQuestions(secretQuestionDirectory, u.UserName)
	if loadErr != nil {
		return nil, dbusutil.ToError(loadErr)
	}
	for _, question := range questions {
		list = append(list, question.id)
	}

	return list, nil
}

// verifySecretAnswersOnDisk loads the stored questions of the user and checks
// the given answers against them. A missing or malformed store is an error so
// callers count it as a failed attempt instead of a pass.
func (u *User) verifySecretAnswersOnDisk(username string, answers map[int]string) ([]int, error) {
	if err := prepareSecretQuestionsStore(); err != nil {
		logger.Warningf("failed to secure secret question store: %v", err)
	}

	questions, err := loadSecretQuestions(secretQuestionDirectory, username)
	if err != nil {
		return nil, err
	}

	return verifySecretAnswers(questions, answers)
}

func (u *User) VerifySecretQuestions(sender dbus.Sender, answers map[int]string) (failed []int, err *dbus.Error) {
	if err := u.checkAuth(sender, true, polkitActionChangeOwnData); err != nil {
		return nil, dbusutil.ToError(err)
	}

	username := u.UserName
	failed, verifyErr := sqVerify(username, func() ([]int, error) {
		// Malformed or incomplete answers are guesses too: verifySecretAnswersOnDisk
		// returns an error so the limiter counts them as a failed attempt.
		return u.verifySecretAnswersOnDisk(username, answers)
	})
	if verifyErr != nil {
		if verifyErr == errSqLimitLocked {
			logger.Warningf("[VerifySecretQuestions] verification denied for user=%s: locked", username)
		} else {
			logger.Warningf("[VerifySecretQuestions] verification error for user=%s: %v", username, verifyErr)
		}
		return nil, dbusutil.ToError(verifyErr)
	}

	if len(failed) > 0 {
		logger.Warningf("[VerifySecretQuestions] verification failed for user=%s, failed questions=%v",
			username, failed)
	}
	return failed, nil
}

func validateSecretQuestionList(list map[int][]byte) error {
	if len(list) != secretQuestionCount {
		return xerrors.Errorf("expected %d secret questions, got %d", secretQuestionCount, len(list))
	}

	for id, encryptedAnswer := range list {
		if id <= 0 {
			return xerrors.Errorf("invalid secret question id %d", id)
		}
		if len(encryptedAnswer) == 0 {
			return xerrors.Errorf("empty secret answer for question %d", id)
		}
		if bytes.ContainsAny(encryptedAnswer, "\r\n") {
			return xerrors.Errorf("secret answer for question %d contains a line break", id)
		}
	}

	return nil
}

const (
	// maxQuestionPayload bounds the payload accepted over the D-Bus unix fd.
	maxQuestionPayload = 10 * 1024
	// sqReadTimeout bounds how long the daemon waits for the client payload so
	// an authorized caller cannot pin a goroutine and a file descriptor forever.
	sqReadTimeout = 10 * time.Minute
)

// sqSetPayload is the JSON document a client writes into the pipe.
type sqSetPayload struct {
	Committed bool                        `json:"committed"`
	Questions []secretQuestionPayloadItem `json:"questions"`
}

type secretQuestionPayloadItem struct {
	ID              int    `json:"id"`
	EncryptedAnswer []byte `json:"encryptedAnswer"`
}

// toQuestionMap converts the payload into the map accepted by
// validateSecretQuestionList. Duplicated ids are rejected explicitly because a
// map would silently collapse them.
func (p *sqSetPayload) toQuestionMap() (map[int][]byte, error) {
	if len(p.Questions) != secretQuestionCount {
		return nil, xerrors.Errorf("expected %d secret questions, got %d",
			secretQuestionCount, len(p.Questions))
	}

	list := make(map[int][]byte, len(p.Questions))
	for _, item := range p.Questions {
		if _, ok := list[item.ID]; ok {
			return nil, xerrors.Errorf("duplicate secret question id %d", item.ID)
		}
		list[item.ID] = item.EncryptedAnswer
	}

	if err := validateSecretQuestionList(list); err != nil {
		return nil, err
	}

	return list, nil
}

// questionStoreContent renders the store file content in a stable order.
func questionStoreContent(list map[int][]byte) []byte {
	ids := make([]int, 0, len(list))
	for id := range list {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	var content bytes.Buffer
	for _, id := range ids {
		content.WriteString(strconv.Itoa(id))
		content.WriteRune(':')
		content.Write(list[id])
		content.WriteRune('\n')
	}

	return content.Bytes()
}

// closeUnixFD closes a file descriptor received over D-Bus. The library does
// not close it automatically, so every early return must call this.
func closeUnixFD(fd dbus.UnixFD) {
	if fd < 0 {
		return
	}
	if err := syscall.Close(int(fd)); err != nil {
		logger.Debugf("close D-Bus unix fd %d failed: %v", fd, err)
	}
}

func readPayloadFromFD(fd dbus.UnixFD) ([]byte, error) {
	if fd < 0 {
		return nil, xerrors.Errorf("invalid unix fd %d", fd)
	}
	file := os.NewFile(uintptr(fd), "")
	if file == nil {
		return nil, xerrors.Errorf("invalid unix fd %d", fd)
	}
	defer file.Close()

	return io.ReadAll(io.LimitReader(file, maxQuestionPayload))
}

type sqAnswersPayload struct {
	Answers map[int]string `json:"answers"`
}

func readAnswersFromFD(fd dbus.UnixFD) (map[int]string, error) {
	data, err := readPayloadFromFD(fd)
	if err != nil {
		return nil, err
	}

	var payload sqAnswersPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}

	return payload.Answers, nil
}

type sqPasswordPayload struct {
	NewPassword string `json:"newPassword"`
}

func readPasswordFromFD(fd dbus.UnixFD) (string, error) {
	data, err := readPayloadFromFD(fd)
	if err != nil {
		return "", err
	}

	var payload sqPasswordPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", err
	}

	return payload.NewPassword, nil
}

const verifiedSessionTTL = 5 * time.Minute

// verifiedSession records a successful security question verification so that
// ResetPassword can be called once without re-verifying. The account identity
// (username + UID) is bound to the proof so deleting or renaming an account and
// reusing its username cannot inherit an old reset session.
type verifiedSession struct {
	username  string
	uid       string
	expiresAt time.Time
}

type verifiedSessionStore struct {
	mu       sync.Mutex
	sessions map[string]*verifiedSession
}

var verifiedSessions = &verifiedSessionStore{sessions: make(map[string]*verifiedSession)}

func (s *verifiedSessionStore) store(sender, username, uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Verify the account still exists with the same identity while holding
	// the store lock, so a concurrent delete/rename cannot leave a stale proof.
	info, err := users.GetUserInfoByUid(uid)
	if err != nil || info.Name != username {
		logger.Warningf("[secretQuestion] drop verified session for account identity change: user=%s uid=%s",
			username, uid)
		return
	}

	s.sessions[sender] = &verifiedSession{
		username:  username,
		uid:       uid,
		expiresAt: time.Now().Add(verifiedSessionTTL),
	}
}

func (s *verifiedSessionStore) take(sender string) (*verifiedSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.sessions[sender]
	if ok {
		delete(s.sessions, sender)
	}
	return session, ok
}

func (s *verifiedSessionStore) invalidate(sender string) {
	s.mu.Lock()
	delete(s.sessions, sender)
	s.mu.Unlock()
}

func (s *verifiedSessionStore) invalidateUser(username, uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for sender, session := range s.sessions {
		if session == nil || session.username == username || (uid != "" && session.uid == uid) {
			delete(s.sessions, sender)
		}
	}
}

func (s *verifiedSessionStore) cleanupExpired(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for sender, session := range s.sessions {
		if session == nil || session.expiresAt.Before(now) {
			delete(s.sessions, sender)
		}
	}
}

var errSqPipeSessionStale = xerrors.New("security question session is no longer active")

// sqPipeSession tracks a pending SetSecretQuestions operation. Sessions are
// keyed by caller and target account so one caller configuring multiple
// accounts does not cancel unrelated setups, while a new setup for the same
// account cancels the previous one.
type sqPipeSession struct {
	key      string
	sender   string
	username string
	uid      string
	cancel   context.CancelFunc
}

type sqPipeSessionStore struct {
	mu       sync.Mutex
	sessions map[string]*sqPipeSession
}

var sqPipeSessions = &sqPipeSessionStore{sessions: make(map[string]*sqPipeSession)}

func sqPipeSessionKey(sender, uid string) string {
	return sender + "\x00" + uid
}

func (s *sqPipeSessionStore) register(sender, username, uid string, cancel context.CancelFunc) *sqPipeSession {
	key := sqPipeSessionKey(sender, uid)
	entry := &sqPipeSession{
		key:      key,
		sender:   sender,
		username: username,
		uid:      uid,
		cancel:   cancel,
	}

	s.mu.Lock()
	old := s.sessions[key]
	s.sessions[key] = entry
	s.mu.Unlock()

	if old != nil && old != entry && old.cancel != nil {
		old.cancel()
	}
	return entry
}

func (s *sqPipeSessionStore) release(entry *sqPipeSession) {
	if entry == nil {
		return
	}

	s.mu.Lock()
	if s.sessions[entry.key] == entry {
		delete(s.sessions, entry.key)
	}
	s.mu.Unlock()
}

// commit performs the write while holding the session lock and only when the
// entry is still the current session. This prevents a cancelled/older writer
// from overwriting newer questions or recreating questions for a deleted user.
func (s *sqPipeSessionStore) commit(entry *sqPipeSession, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if entry == nil || s.sessions[entry.key] != entry {
		return errSqPipeSessionStale
	}
	return fn()
}

func (s *sqPipeSessionStore) cancelUser(username, uid string) {
	var cancels []context.CancelFunc

	s.mu.Lock()
	for key, entry := range s.sessions {
		if entry == nil || (uid != "" && entry.uid == uid) || (username != "" && entry.username == username) {
			delete(s.sessions, key)
			if entry != nil && entry.cancel != nil {
				cancels = append(cancels, entry.cancel)
			}
		}
	}
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
}

// SetSecretQuestions accepts the questions over a pipe: the caller passes the
// read end, the daemon authenticates first and only then starts reading.
// The caller commits by writing the JSON payload and closing the write end;
// closing the write end without data cancels the operation.
func (u *User) SetSecretQuestions(sender dbus.Sender, questionsFd dbus.UnixFD) *dbus.Error {
	username := u.UserName
	uid := u.Uid
	key := string(sender)
	logger.Infof("[SetSecretQuestions] user=%s", username)

	if questionsFd < 0 {
		return dbusutil.ToError(xerrors.New("invalid questions fd"))
	}
	readerFile := os.NewFile(uintptr(questionsFd), "")
	if readerFile == nil {
		_ = syscall.Close(int(questionsFd))
		return dbusutil.ToError(xerrors.New("invalid questions fd"))
	}

	ctx, cancel := context.WithCancel(context.Background())
	entry := sqPipeSessions.register(key, username, uid, cancel)

	dropSession := func() {
		cancel()
		sqPipeSessions.release(entry)
	}

	connUID, err := u.service.GetConnUID(key)
	if err != nil {
		logger.Warningf("[SetSecretQuestions] get conn uid failed for user=%s sender=%s: %v",
			username, key, err)
		readerFile.Close()
		dropSession()
		return dbusutil.ToError(err)
	}

	if u.isSelf(connUID) {
		// Changing own questions only accepts password authentication.
		err = checkAuth(polkitActionChangeSecurityQuestions, key)
	} else {
		// checkAuth upgrades the action to user-administration for other users.
		err = u.checkAuth(sender, false, polkitActionChangeOwnData)
	}
	if err != nil {
		readerFile.Close()
		dropSession()
		logger.Warningf("[SetSecretQuestions] auth failed for user=%s: %v", username, err)
		return dbusutil.ToError(err)
	}

	go func() {
		defer cancel()
		defer sqPipeSessions.release(entry)
		defer readerFile.Close()

		type readResult struct {
			data []byte
			err  error
		}
		ch := make(chan readResult, 1)
		go func() {
			data, readErr := io.ReadAll(io.LimitReader(readerFile, maxQuestionPayload))
			ch <- readResult{data: data, err: readErr}
		}()

		timer := time.NewTimer(sqReadTimeout)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			logger.Infof("[SetSecretQuestions] cancelled for user=%s", username)
			return
		case <-timer.C:
			logger.Warningf("[SetSecretQuestions] payload timeout for user=%s", username)
			return
		case result := <-ch:
			if result.err != nil {
				logger.Warningf("[SetSecretQuestions] read error: %v", result.err)
				return
			}
			if len(result.data) == 0 {
				logger.Infof("[SetSecretQuestions] empty data (cancelled) for user=%s", username)
				return
			}

			var payload sqSetPayload
			if err := json.Unmarshal(result.data, &payload); err != nil {
				logger.Warningf("[SetSecretQuestions] invalid json: %v", err)
				return
			}
			if !payload.Committed {
				logger.Infof("[SetSecretQuestions] not committed, discarded for user=%s", username)
				return
			}

			list, err := payload.toQuestionMap()
			if err != nil {
				logger.Warningf("[SetSecretQuestions] invalid payload: %v", err)
				return
			}

			err = sqPipeSessions.commit(entry, func() error {
				info, lookupErr := users.GetUserInfoByUid(uid)
				if lookupErr != nil {
					return xerrors.Errorf("account %s no longer exists: %w", username, lookupErr)
				}
				if info.Name != username {
					return xerrors.Errorf("account %s was renamed to %s", username, info.Name)
				}
				if err := prepareSecretQuestionsStore(); err != nil {
					return err
				}
				return writeSecretQuestions(secretQuestionDirectory, username,
					questionStoreContent(list))
			})
			if err != nil {
				logger.Warningf("[SetSecretQuestions] save failed for user=%s: %v", username, err)
				return
			}
			logger.Infof("[SetSecretQuestions] saved for user=%s", username)
		}
	}()

	return nil
}

// VerifySecretQuestionsForReset verifies the answers in the password reset
// flow and, on success, opens a one-time session for ResetPassword.
func (u *User) VerifySecretQuestionsForReset(sender dbus.Sender,
	answersFd dbus.UnixFD) (failed []int, err *dbus.Error) {
	username := u.UserName
	uid := u.Uid
	logger.Infof("[VerifySecretQuestionsForReset] user=%s", username)

	if authErr := checkAuthWithUser(polkitActionResetPassword, string(sender), username); authErr != nil {
		closeUnixFD(answersFd)
		logger.Warningf("[VerifySecretQuestionsForReset] auth failed for user=%s: %v",
			username, authErr)
		err = dbusutil.ToError(authErr)
		return
	}

	if !sqAllow(username) {
		closeUnixFD(answersFd)
		logger.Infof("[VerifySecretQuestionsForReset] user=%s security questions locked", username)
		err = dbusutil.ToError(errSqLimitLocked)
		return
	}

	answers, readErr := readAnswersFromFD(answersFd)
	if readErr != nil {
		logger.Warningf("[VerifySecretQuestionsForReset] failed to read fd: %v", readErr)
		err = dbusutil.ToError(xerrors.New("failed to read payload"))
		return
	}

	failed, verifyErr := sqVerify(username, func() ([]int, error) {
		return u.verifySecretAnswersOnDisk(username, answers)
	})
	if verifyErr != nil {
		err = dbusutil.ToError(verifyErr)
		if verifyErr == errSqLimitLocked {
			logger.Infof("[VerifySecretQuestionsForReset] user=%s security questions locked", username)
		} else {
			logger.Warningf("[VerifySecretQuestionsForReset] verification error for user=%s: %v",
				username, verifyErr)
		}
		return
	}

	if len(failed) == 0 {
		verifiedSessions.store(string(sender), username, uid)
		logger.Infof("[VerifySecretQuestionsForReset] user=%s verification passed", username)
	} else {
		logger.Infof("[VerifySecretQuestionsForReset] user=%s verification failed, failed questions=%v",
			username, failed)
	}

	return
}

// ResetPassword resets the password of a user whose security questions were
// verified in this session.
func (u *User) ResetPassword(sender dbus.Sender, passwordFd dbus.UnixFD) *dbus.Error {
	logger.Infof("[ResetPassword] user=%s", u.UserName)

	if authErr := checkAuthWithUser(polkitActionResetPassword, string(sender), u.UserName); authErr != nil {
		closeUnixFD(passwordFd)
		logger.Warningf("[ResetPassword] auth failed for user=%s: %v", u.UserName, authErr)
		return dbusutil.ToError(authErr)
	}

	newPassword, readErr := readPasswordFromFD(passwordFd)
	if readErr != nil {
		logger.Warningf("[ResetPassword] failed to read fd: %v", readErr)
		return dbusutil.ToError(xerrors.New("failed to read payload"))
	}
	if len(newPassword) == 0 {
		logger.Warning("[ResetPassword] empty password")
		return dbusutil.ToError(xerrors.New("invalid password"))
	}

	session, ok := verifiedSessions.take(string(sender))
	if !ok {
		logger.Warning("[ResetPassword] no verified session for caller")
		return dbusutil.ToError(xerrors.New("verification required"))
	}
	if session == nil || session.expiresAt.Before(time.Now()) {
		logger.Warning("[ResetPassword] invalid or expired session")
		return dbusutil.ToError(xerrors.New("session expired"))
	}
	if session.username != u.UserName || session.uid != u.Uid {
		logger.Warningf("[ResetPassword] session identity mismatch: sessionUser=%s sessionUid=%s user=%s uid=%s",
			session.username, session.uid, u.UserName, u.Uid)
		return dbusutil.ToError(xerrors.New("session does not match user"))
	}

	// The /etc/shadow entry of a just created user may not be visible through
	// NSS yet, so wait for it before changing the password.
	for count := 10; ; count-- {
		_, err := users.GetShadowInfo(u.UserName)
		if err == nil {
			break
		}
		if count == 1 {
			logger.Warningf("[ResetPassword] timeout waiting for shadow info for user: %s", u.UserName)
			return dbusutil.ToError(err)
		}
		time.Sleep(time.Second)
	}

	if err := users.ModifyPasswd(newPassword, u.UserName); err != nil {
		logger.Warningf("[ResetPassword] modify password failed for user %s: %v", u.UserName, err)
		return dbusutil.ToError(err)
	}
	logger.Infof("[ResetPassword] password changed successfully for user: %s", u.UserName)

	auth := authenticate.NewAuthenticate(u.service.Conn())
	if err := auth.ResetLimits(0, u.UserName); err != nil {
		logger.Warningf("[ResetPassword] reset limits failed: %v", err)
	}

	sqReset(u.UserName)

	// The password changed without the original one, so the login keyring can
	// no longer be unlocked and must be removed.
	if err := removeLoginKeyring(u); err != nil {
		logger.Warningf("[ResetPassword] remove login keyring failed: %v", err)
	}

	return nil
}

// InvalidateVerificationSession lets the caller drop its verification session,
// for example when the reset password dialog is closed.
func (u *User) InvalidateVerificationSession(sender dbus.Sender) *dbus.Error {
	verifiedSessions.invalidate(string(sender))
	logger.Infof("[InvalidateVerificationSession] session invalidated for sender=%s", string(sender))
	return nil
}

// startVerifiedSessionCleaner periodically removes expired verification sessions.
func startVerifiedSessionCleaner() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for now := range ticker.C {
		verifiedSessions.cleanupExpired(now)
	}
}

// GetSqLimits returns the security question verification limits of the user.
func (u *User) GetSqLimits(sender dbus.Sender) (locked bool, maxTries int, numFailures int,
	unlockTime string, busErr *dbus.Error) {
	if authErr := u.checkAuth(sender, true, polkitActionChangeOwnData); authErr != nil {
		logger.Warningf("[GetSqLimits] access denied for user=%s: %v", u.UserName, authErr)
		return false, 0, 0, "", dbusutil.ToError(authErr)
	}

	locked, maxTries, numFailures, unlockAt := sqGetLimits(u.UserName)
	if !unlockAt.IsZero() {
		unlockTime = unlockAt.Format(time.RFC3339)
	}
	logger.Infof("[GetSqLimits] user=%s locked=%v maxTries=%d numFailures=%d unlockTime=%s",
		u.UserName, locked, maxTries, numFailures, unlockTime)

	return
}

func (u *User) SetSecretKey(sender dbus.Sender, secretKey string) *dbus.Error {
	err := u.checkAuth(sender, true, polkitActionUserAdministration)
	if err != nil {
		return dbusutil.ToError(err)
	}

	if u.uadpInterface == nil {
		return nil
	}
	err = u.uadpInterface.Set(0, u.UserName, []uint8(secretKey))
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) GetSecretKey(sender dbus.Sender, username string) (string, *dbus.Error) {
	// Prevent cross-user secret key access: the selfPass shortcut in
	// checkAuth only verifies that the caller owns *this* User DBus object,
	// not that username matches the object owner. Force full Polkit auth
	// whenever username differs from u.UserName.
	selfPass := username == u.UserName
	err := u.checkAuth(sender, selfPass, polkitActionUserAdministration)
	if err != nil {
		return "", dbusutil.ToError(err)
	}
	if u.uadpInterface == nil {
		return "", nil
	}
	key, err := u.uadpInterface.Get(0, username)
	if err != nil {
		return string(key), dbusutil.ToError(err)
	}
	return string(key), nil
}

// HasSecretKey reports whether the user has registered a UADP secret key.
// It returns a boolean only, so no authorization is required; the greeter and
// the control center use it to detect daemon support and to decide whether the
// security question reset entry should be shown.
func (u *User) HasSecretKey() (bool, *dbus.Error) {
	logger.Debugf("[HasSecretKey] user=%s", u.UserName)
	if u.uadpInterface == nil {
		return false, nil
	}
	names, err := u.uadpInterface.ListName(0)
	if err != nil {
		logger.Warningf("[HasSecretKey] ListName failed: %v", err)
		return false, dbusutil.ToError(err)
	}
	for _, name := range names {
		if name == u.UserName {
			return true, nil
		}
	}
	return false, nil
}

func (u *User) DeleteSecretKey(sender dbus.Sender) *dbus.Error {
	err := u.checkAuth(sender, true, polkitActionUserAdministration)
	if err != nil {
		return dbusutil.ToError(err)
	}

	if u.uadpInterface == nil {
		return nil
	}
	err = u.uadpInterface.Delete(0, u.UserName)
	if err != nil {
		return dbusutil.ToError(err)
	}
	return nil
}

func (u *User) deleteSecretKey() error {
	if u.uadpInterface == nil {
		logger.Warning("uadpInterface is nil")
		return nil
	}

	return u.uadpInterface.Delete(0, u.UserName)
}
