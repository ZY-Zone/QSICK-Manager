package launcher

// 开机自启与"启动器起来后自动拉起 QSICK"。

// SetStartupOptions 保存两个启动相关的开关；开机自启同时同步注册表。
func (l *Launcher) SetStartupOptions(startWithWindows, autoStartQSICK bool) error {
	if err := syncRunAtLogin(startWithWindows); err != nil {
		return err
	}
	l.mu.Lock()
	l.settings.StartWithWindows = startWithWindows
	l.settings.AutoStartQSICK = autoStartQSICK
	settings := l.settings
	l.mu.Unlock()
	return saveSettings(settings)
}

// AutoStartQSICK 报告是否要在启动器就绪后自动拉起 QSICK。
func (l *Launcher) AutoStartQSICK() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings.AutoStartQSICK
}

// StartWithWindows 报告设置里的开机自启开关。
func (l *Launcher) StartWithWindows() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings.StartWithWindows
}

// MaybeAutoStartQSICK 在设置打开时自动拉起 QSICK（已安装、且当前没在跑才动）。
func (l *Launcher) MaybeAutoStartQSICK() {
	if !l.AutoStartQSICK() {
		return
	}
	// 启动模式未知时绝不自动拉起：界面会先提示用户选择，选完再启动。
	if !l.StartupModeKnown() {
		l.progress.logf("尚未选择启动模式，暂不自动启动 QSICK")
		return
	}
	l.mu.Lock()
	dir := l.settings.InstallDir
	l.mu.Unlock()
	if !qsickInstalled(dir) || l.Running() {
		return
	}
	l.progress.logf("按设置自动启动 QSICK")
	if _, err := l.Start(); err != nil {
		l.progress.logf("自动启动 QSICK 失败：%v", err)
	}
}

// EnsureStartupRegistry 校正登录启动项（exe 被移动过时重新写一遍）。
func (l *Launcher) EnsureStartupRegistry() {
	if !l.StartWithWindows() {
		return
	}
	if err := syncRunAtLogin(true); err != nil {
		l.progress.logf("校正开机自启失败：%v", err)
	}
}
