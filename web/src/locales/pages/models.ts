// [en, ja, zh-CN, zh-TW, ko]
import type { PageTable } from '../../i18n'
const tbl: PageTable = {
  "models.title": ["Models", "モデル", "模型", "模型", "모델"],
  "models.load_fail": ["Could not load the model list: ", "モデル一覧を読み込めません：", "无法读取模型列表：", "無法讀取模型列表：", "모델 목록을 불러올 수 없습니다: "],
  "models.loading": ["Loading…", "読み込み中…", "加载中…", "載入中…", "불러오는 중…"],
  "models.installed": ["Installed models ({n})", "インストール済みモデル（{n}）", "已安装模型（{n}）", "已安裝模型（{n}）", "설치된 모델 ({n})"],
  "models.available": ["Available models ({n})", "利用できるモデル（{n}）", "可用模型（{n}）", "可用模型（{n}）", "사용 가능한 모델 ({n})"],
  "models.refresh": ["Refresh", "更新", "刷新", "重新整理", "새로고침"],
  "models.empty": ["No models yet.", "モデルはまだありません。", "还没有模型。", "還沒有模型。", "아직 모델이 없습니다."],
  "models.name": ["Name", "名前", "名称", "名稱", "이름"],
  "models.params": ["Parameters", "パラメータ数", "参数量", "參數量", "파라미터"],
  "models.quant": ["Quantization", "量子化", "量化", "量化", "양자화"],
  "models.size": ["Size", "サイズ", "大小", "大小", "크기"],
  "models.modified": ["Modified", "更新日時", "修改时间", "修改時間", "수정 시각"],
  "models.status": ["Status", "状態", "状态", "狀態", "상태"],
  "models.loaded": ["Loaded", "ロード済み", "已加载", "已載入", "로드됨"],
  "models.idle": ["Idle", "待機中", "空闲", "閒置", "대기"],
  "cap.completion": ["Chat", "チャット", "对话", "對話", "채팅"],
  "cap.vision": ["Vision", "画像理解", "看图", "看圖", "이미지 이해"],
  "cap.tools": ["Tools", "ツール", "工具", "工具", "도구"],
  "cap.thinking": ["Thinking", "思考", "思考", "思考", "사고"],
  "cap.embedding": ["Embedding", "埋め込み", "向量", "向量", "임베딩"],
  "cap.insert": ["Fill-in", "補完", "补全", "補全", "채우기"],
  "cap.image": ["Image generation", "画像生成", "生成图片", "產生圖片", "이미지 생성"],
  "cap.embed_only": ["Embedding model: turns text into vectors for search / RAG; it cannot chat. You can run an embedding test on the Chat page.", "埋め込みモデル：テキストをベクトルに変換します（検索 / RAG 用）。会話はできません。「チャット」画面で埋め込みテストができます。", "向量模型：只能把文字转成向量（知识库检索 / RAG 用），不能对话；可在「对话」页做向量测试", "向量模型：只能把文字轉成向量（知識庫檢索 / RAG 用），不能對話；可在「對話」頁做向量測試", "임베딩 모델: 텍스트를 벡터로 바꿉니다 (검색 / RAG용). 대화는 할 수 없으며 \"채팅\" 화면에서 임베딩 테스트를 할 수 있습니다."],
  "cap.no_chat": [" (no chat)", "（会話不可）", "（不能对话）", "（不能對話）", " (대화 불가)"],
}
export default tbl
