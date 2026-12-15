package core

import "time"

// 调用方持有 Pool.mu；在选号时复制分组，不在生图热路径查询数据库。
func (p *Pool) accountGroupSnapshot(a Account) Account {
	a.GroupID = firstString(a.GroupID, defaultAccountGroup)
	a.GroupName = p.groupNames[a.GroupID]
	return a
}

func (p *Pool) setGroupName(id, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.groupNames[id] = name
}

// 仅用于已经提交成功的管理操作；每批最多 200 个账号，旧的在途刷新不能覆盖分组。
func (p *Pool) updateAccountGroups(ids []string, group, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// 名称只在首次遇到时补齐；批量移动不能用任务开始时的旧名称覆盖并发改名。
	if name != "" && p.groupNames[group] == "" {
		p.groupNames[group] = name
	}
	for _, id := range ids {
		if e := p.all[id]; e != nil && !e.deleted {
			e.a.GroupID = group
			e.a.Revision = max(e.a.Revision+1, time.Now().UnixNano())
			e.groupRevision = e.a.Revision
		}
	}
}
