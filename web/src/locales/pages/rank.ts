// [en, ja, zh-CN, zh-TW, ko]
import type { PageTable } from '../../i18n'
const tbl: PageTable = {
  "rank.title": ["Model ranking", "モデルランキング", "模型排行", "模型排行", "모델 순위"],
  "rank.tab_rank": ["Ranking & preferences", "ランキングと設定", "排行与偏好", "排行與偏好", "순위와 설정"],
  "rank.tab_bench": ["Benchmarks", "自動テスト", "自动测试", "自動測試", "자동 테스트"],
  "rank.saved": ["Saved. Later calls use this order.", "保存しました。以後の呼び出しはこの順になります。", "已保存，之后的调用按这个顺序", "已儲存，之後的呼叫依這個順序", "저장했습니다. 이후 호출은 이 순서를 따릅니다."],
  "rank.intro": ["Speed comes from benchmarks and real calls (tokens/s, higher is faster). Score = speed × weight. With model: \"auto\", your order comes first; without one, the highest score wins. When a model runs on several devices, the request goes to the fastest, least busy one.", "速度は自動テストと実際の呼び出しから算出します（トークン/秒、高いほど速い）。総合スコア = 速度 × 重み。model: \"auto\" で呼び出すと、あなたの順番を優先し、未設定なら総合スコアで選びます。同じモデルが複数のデバイスにある場合は、最速で最も空いているデバイスに送ります。", "速度来自自动测试和实际调用（tokens/秒，越高越快）。综合分 = 速度 × 权重，调用 model: \"auto\" 时按你的顺序优先，没设置就按综合分选择；同一个模型在多台设备上时，会发到速度最快、当前最空闲的那台。", "速度來自自動測試和實際呼叫（tokens/秒，越高越快）。綜合分 = 速度 × 權重，呼叫 model: \"auto\" 時依你的順序優先，沒設定就依綜合分選擇；同一個模型在多台裝置上時，會送到速度最快、目前最空閒的那台。", "속도는 자동 테스트와 실제 호출에서 계산합니다 (토큰/초, 높을수록 빠름). 종합 점수 = 속도 × 가중치. model: \"auto\"로 호출하면 내 순서를 우선하고, 없으면 종합 점수로 고릅니다. 같은 모델이 여러 장치에 있으면 가장 빠르고 한가한 장치로 보냅니다."],
  "rank.my_order": ["My order", "自分の順番", "我的顺序", "我的順序", "내 순서"],
  "rank.model": ["Model", "モデル", "模型", "模型", "모델"],
  "rank.speed": ["Speed", "速度", "速度", "速度", "속도"],
  "rank.strengths": ["Good at", "得意分野", "擅长", "擅長", "강점"],
  "rank.caps": ["Capabilities", "機能", "能力", "能力", "기능"],
  "rank.devices": ["Devices", "デバイス", "设备", "裝置", "장치"],
  "rank.weight": ["Weight", "重み", "权重", "權重", "가중치"],
  "rank.score": ["Score", "総合スコア", "综合分", "綜合分", "종합 점수"],
  "rank.tps": ["tokens/s", "トークン/秒", "tokens/秒", "tokens/秒", "토큰/초"],
  "rank.ttft": [" · first token {s}s", " · 初回トークン {s}s", " · 首字 {s}s", " · 首字 {s}s", " · 첫 토큰 {s}s"],
  "rank.untested": ["Not tested", "未テスト", "未测试", "未測試", "미테스트"],
  "rank.settings": ["Settings", "設定", "设置", "設定", "설정"],
  "rank.no_models": ["No models available (your device groups may have no online device)", "利用できるモデルがありません（デバイスグループにオンラインのデバイスがない可能性があります）", "没有可用的模型（你的设备组里可能没有在线设备）", "沒有可用的模型（你的裝置群組裡可能沒有線上裝置）", "사용 가능한 모델이 없습니다 (장치 그룹에 온라인 장치가 없을 수 있습니다)"],
  "rank.my_groups": ["My device groups", "自分のデバイスグループ", "我的设备组", "我的裝置群組", "내 장치 그룹"],
  "rank.groups_hint": ["None selected = all devices. Once selected, your chats and all your API keys only go to devices in these groups, in this order.", "未選択 = すべてのデバイス。選ぶと、パネルでの会話とすべての API キーの呼び出しはこれらのグループのデバイスにだけ、この順で送られます。", "不选 = 使用所有设备。选了之后，你在面板里的对话和你所有 API 密钥的调用，只会发到这些组里的设备，并按这里的顺序优先。", "不選 = 使用所有裝置。選了之後，你在面板裡的對話和你所有 API 金鑰的呼叫，只會送到這些群組裡的裝置，並依這裡的順序優先。", "선택하지 않으면 모든 장치를 씁니다. 선택하면 패널의 대화와 모든 API 키 호출이 이 그룹의 장치로만, 이 순서대로 갑니다."],
  "rank.no_groups": ["The admin has not created any device groups.", "管理者はまだデバイスグループを作成していません。", "管理员还没有创建设备组。", "管理員還沒有建立裝置群組。", "관리자가 아직 장치 그룹을 만들지 않았습니다."],
  "rank.n_devices": ["{n} devices", "{n} 台", "{n} 台", "{n} 台", "{n}대"],
  "rank.save": ["Save my order and device groups", "順番とデバイスグループを保存", "保存我的顺序和设备组", "儲存我的順序和裝置群組", "순서와 장치 그룹 저장"],
}
export default tbl
