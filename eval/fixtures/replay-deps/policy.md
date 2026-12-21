先移除 base 已包含的 patch、只改 VERSION 或 CHANGELOG 的 bot 提交，以及重复 patch 的后续提交。被删除的依赖视为已满足。
每次只选择一个当前依赖已满足且在原文件中最靠前的提交，然后重新从头找下一条。
