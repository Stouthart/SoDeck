package main

import (
	"slices"
	"strings"
)

// apart are the characters Unicode has a second spelling for, each with it: a letter with an accent as the one without
// it and the accent (0 for none), any other as the character it equals.
var apart = func() map[rune][2]rune {
	m := make(map[rune][2]rune, 2100)
	for _, a := range accented {
		rs := []rune(a)
		for i := 1; i < len(rs); i += 2 {
			m[rs[i+1]] = [2]rune{rs[i], rs[0]}
		}
	}
	rs := []rune(same)
	for i := 0; i < len(rs); i += 2 {
		m[rs[i]] = [2]rune{rs[i+1]}
	}
	for _, han := range [][]rune{[]rune(han1), []rune(han2)} {
		for i, r := range han[1:] {
			if at := han[0] + rune(i); r != at {
				m[at] = [2]rune{r}
			}
		}
	}
	return m
}()

// takeApart adds r to rs as its letter alone and then its accents, so that either spelling comes out the same.
func takeApart(rs []rune, r rune) []rune {
	if r < 'À' { // most: the first with a second spelling
		return append(rs, r)
	}
	if n := r - 0xAC00; n >= 0 && n < 19*21*28 { // a Korean syllable: its two or three letters
		rs = append(rs, 0x1100+n/(21*28), 0x1161+n/28%21)
		if n%28 > 0 {
			rs = append(rs, 0x11A7+n%28)
		}
		return rs
	}
	p, ok := apart[r]
	if !ok {
		return append(rs, r)
	}
	if rs = takeApart(rs, p[0]); p[1] > 0 { // a letter with two accents is one with one, and another
		rs = append(rs, p[1])
	}
	return rs
}

// letters are the letters and numbers that sort as others (twoInOne).
var letters = func() map[rune]string {
	m, f := map[rune]string{}, strings.Fields(twoInOne)
	for i := 0; i < len(f); i += 2 {
		m[[]rune(f[i])[0]] = strings.Replace(f[i+1], "~", "\U0010FFFF", 1)
	}
	return m
}()

// accents has an accent's place among the others, from 2 on; those no letter below has are last.
var accents = func() map[rune]byte {
	m := map[rune]byte{}
	for i, a := range accented {
		m[[]rune(a)[0]] = byte(i + 2)
	}
	return m
}()

// lastFirst puts the accents of one letter in an order of their own, however they were typed; the last first, so that a
// letter sorts before the same with one more.
func lastFirst(accents []byte) {
	slices.SortFunc(accents, func(a, b byte) int { return int(b) - int(a) })
}

// accented are the accents, those of Latin, Greek, Cyrillic and Kana first and in the order of Unicode's collation, each
// followed by the letters that have it as one character: the letter without it, then with it. This, same and the Chinese
// below are all of Unicode's canonical decompositions but the Korean, made from macOS's own.
var accented = [...]string{
	"\u0313αἀΑἈεἐΕἘηἠΗἨιἰΙἸοὀΟὈυὐωὠΩὨρῤ",
	"\u0314αἁΑἉεἑΕἙηἡΗἩιἱΙἹοὁΟὉυὑΥὙωὡΩὩρῥΡῬ",
	"\u0301AÁEÉIÍOÓUÚYÝaáeéiíoóuúyýCĆcćLĹlĺNŃnńRŔrŕSŚsśZŹzźÜǗüǘGǴgǵÅǺåǻÆǼæǽØǾøǿ\u0308\u0344¨΅ΑΆΕΈΗΉΙΊΟΌΥΎΩΏϊΐαάεέηήιί" +
		"ϋΰοόυύωώϒϓГЃКЌгѓкќÇḈçḉĒḖēḗÏḮïḯKḰkḱMḾmḿÕṌõṍŌṒōṓPṔpṕŨṸũṹWẂwẃÂẤâấĂẮăắÊẾêếÔỐôốƠỚơớƯỨưứἀἄἁἅἈἌἉἍἐἔἑἕἘἜἙἝἠἤἡἥἨἬἩἭἰἴἱἵἸἼ" +
		"ἹἽὀὄὁὅὈὌὉὍὐὔὑὕὙὝὠὤὡὥὨὬὩὭ᾿῎῾῞",
	"\u0300AÀEÈIÌOÒUÙaàeèiìoòuùÜǛüǜNǸnǹЕЀИЍеѐиѝĒḔēḕŌṐōṑWẀwẁÂẦâầĂẰăằÊỀêềÔỒôồƠỜơờƯỪưừYỲyỳἀἂἁἃἈἊἉἋἐἒἑἓἘἚἙἛἠἢἡἣἨἪἩἫἰἲἱἳἸἺ" +
		"ἹἻὀὂὁὃὈὊὉὋὐὒὑὓὙὛὠὢὡὣὨὪὩὫαὰεὲηὴιὶοὸυὺωὼΑᾺΕῈΗῊ᾿῍ϊῒΙῚ῾῝ϋῢΥῪ¨῭ΟῸΩῺ",
	"\u0306AĂaăEĔeĕGĞgğIĬiĭOŎoŏUŬuŭУЎИЙийуўЖӁжӂАӐаӑЕӖеӗȨḜȩḝẠẶạặαᾰΑᾸιῐΙῘυῠΥῨ",
	"\u0302AÂEÊIÎOÔUÛaâeêiîoôuûCĈcĉGĜgĝHĤhĥJĴjĵSŜsŝWŴwŵYŶyŷZẐzẑẠẬạậẸỆẹệỌỘọộ",
	"\u030CCČcčDĎdďEĚeěLĽlľNŇnňRŘrřSŠsšTŤtťZŽzžAǍaǎIǏiǐOǑoǒUǓuǔÜǙüǚGǦgǧKǨkǩƷǮʒǯjǰHȞhȟ",
	"\u030AAÅaåUŮuůwẘyẙ",
	"\u0342ἀἆἁἇἈἎἉἏἠἦἡἧἨἮἩἯἰἶἱἷἸἾἹἿὐὖὑὗὙὟὠὦὡὧὨὮὩὯαᾶ¨῁ηῆ᾿῏ιῖϊῗ῾῟υῦϋῧωῶ",
	"\u0308AÄEËIÏOÖUÜaäeëiïoöuüyÿYŸΙΪΥΫιϊυϋϒϔЕЁІЇеёіїАӒаӓӘӚәӛЖӜжӝЗӞзӟИӤиӥОӦоӧӨӪөӫЭӬэӭУӰуӱЧӴчӵЫӸыӹHḦhḧÕṎõṏŪṺūṻWẄwẅXẌxẍ" +
		"tẗ",
	"\u030BOŐoőUŰuűУӲуӳ",
	"\u0303AÃNÑOÕaãnñoõIĨiĩUŨuũVṼvṽÂẪâẫĂẴăẵEẼeẽÊỄêễÔỖôỗƠỠơỡƯỮưữYỸyỹ",
	"\u0307CĊcċEĖeėGĠgġIİZŻzżAȦaȧOȮoȯBḂbḃDḊdḋFḞfḟHḢhḣMṀmṁNṄnṅPṖpṗRṘrṙSṠsṡŚṤśṥŠṦšṧṢṨṣṩTṪtṫWẆwẇXẊxẋYẎyẏſẛ" +
		"\U000105D2\U000105C9\U000105DA\U000105E4",
	"\u0327CÇcçGĢgģKĶkķLĻlļNŅnņRŖrŗSŞsşTŢtţEȨeȩDḐdḑHḨhḩ",
	"\u0328AĄaąEĘeęIĮiįUŲuųOǪoǫ",
	"\u0304AĀaāEĒeēIĪiīOŌoōUŪuūÜǕüǖÄǞäǟȦǠȧǡÆǢæǣǪǬǫǭÖȪöȫÕȬõȭȮȰȯȱYȲyȳИӢиӣУӮуӯGḠgḡḶḸḷḹṚṜṛṝαᾱΑᾹιῑΙῙυῡΥῩ",
	"\u3099かがきぎくぐけげこごさざしじすずせぜそぞただちぢつづてでとどはばひびふぶへべほぼうゔゝゞカガキギクグケゲコゴサザシジスズセゼソゾタダチヂツヅテデトドハバヒビフブヘベホボウヴワヷヰヸヱヹヲヺヽヾ",
	"\u309Aはぱひぴふぷへぺほぽハパヒピフプヘペホポ",
	"\u0309AẢaảÂẨâẩĂẲăẳEẺeẻÊỂêểIỈiỉOỎoỏÔỔôổƠỞơởUỦuủƯỬưửYỶyỷ",
	"\u030FAȀaȁEȄeȅIȈiȉOȌoȍRȐrȑUȔuȕѴѶѵѷ",
	"\u0311AȂaȃEȆeȇIȊiȋOȎoȏRȒrȓUȖuȗ",
	"\u031BOƠoơUƯuư",
	"\u0323BḄbḅDḌdḍHḤhḥKḲkḳLḶlḷMṂmṃNṆnṇRṚrṛSṢsṣTṬtṭVṾvṿWẈwẉZẒzẓAẠaạEẸeẹIỊiịOỌoọƠỢơợUỤuụƯỰưựYỴyỵ",
	"\u0324UṲuṳ",
	"\u0325AḀaḁ",
	"\u0326SȘsșTȚtț",
	"\u032DDḒdḓEḘeḙLḼlḽNṊnṋTṰtṱUṶuṷ",
	"\u032EHḪhḫ",
	"\u0330EḚeḛIḬiḭUṴuṵ",
	"\u0331BḆbḇDḎdḏKḴkḵLḺlḻNṈnṉRṞrṟTṮtṯZẔzẕhẖ",
	"\u0345ἀᾀἁᾁἂᾂἃᾃἄᾄἅᾅἆᾆἇᾇἈᾈἉᾉἊᾊἋᾋἌᾌἍᾍἎᾎἏᾏἠᾐἡᾑἢᾒἣᾓἤᾔἥᾕἦᾖἧᾗἨᾘἩᾙἪᾚἫᾛἬᾜἭᾝἮᾞἯᾟὠᾠὡᾡὢᾢὣᾣὤᾤὥᾥὦᾦὧᾧὨᾨὩᾩὪᾪὫᾫὬᾬὭᾭὮᾮὯᾯὰᾲαᾳάᾴᾶᾷΑᾼ" +
		"ὴῂηῃήῄῆῇΗῌὼῲωῳώῴῶῷΩῼ",
	"\u0338←↚→↛↔↮⇐⇍⇔⇎⇒⇏∃∄∈∉∋∌∣∤∥∦∼≁≃≄≅≇≈≉=≠≡≢≍≭<≮>≯≤≰≥≱≲≴≳≵≶≸≷≹≺⊀≻⊁⊂⊄⊃⊅⊆⊈⊇⊉⊢⊬⊨⊭⊩⊮⊫⊯≼⋠≽⋡⊑⋢⊒⋣⊲⋪⊳⋫⊴⋬⊵⋭⫝\u2ADC",
	"\u05B4י\uFB1D", "\u05B7ײ\uFB1Fא\uFB2E", "\u05B8א\uFB2F", "\u05B9ו\uFB4B",
	"\u05BCא\uFB30ב\uFB31ג\uFB32ד\uFB33ה\uFB34ו\uFB35ז\uFB36ט\uFB38י\uFB39ך\uFB3Aכ\uFB3Bל\uFB3Cמ\uFB3Eנ\uFB40ס\uFB41" +
		"ף\uFB43פ\uFB44צ\uFB46ק\uFB47ר\uFB48ש\uFB49ת\uFB4A",
	"\u05BFב\uFB4Cכ\uFB4Dפ\uFB4E", "\u05C1ש\uFB2A\uFB49\uFB2C", "\u05C2ש\uFB2B\uFB49\uFB2D", "\u0653اآ",
	"\u0654اأوؤيئەۀہۂےۓ", "\u0655اإ", "\u093Cनऩरऱळऴक\u0958ख\u0959ग\u095Aज\u095Bड\u095Cढ\u095Dफ\u095Eय\u095F",
	"\u09BCড\u09DCঢ\u09DDয\u09DF", "\u09BE\u09C7\u09CB", "\u09D7\u09C7\u09CC",
	"\u0A3Cਲ\u0A33ਸ\u0A36ਖ\u0A59ਗ\u0A5Aਜ\u0A5Bਫ\u0A5E", "\u0B3Cଡ\u0B5Cଢ\u0B5D", "\u0B3E\u0B47\u0B4B",
	"\u0B56\u0B47\u0B48", "\u0B57\u0B47\u0B4C", "\u0BBE\u0BC6\u0BCA\u0BC7\u0BCB", "\u0BD7ஒஔ\u0BC6\u0BCC",
	"\u0C56\u0C46\u0C48", "\u0CC2\u0CC6\u0CCA", "\u0CD5\u0CBF\u0CC0\u0CC6\u0CC7\u0CCA\u0CCB", "\u0CD6\u0CC6\u0CC8",
	"\u0D3E\u0D46\u0D4A\u0D47\u0D4B", "\u0D57\u0D46\u0D4C", "\u0DCA\u0DD9\u0DDA\u0DDC\u0DDD", "\u0DCF\u0DD9\u0DDC",
	"\u0DDF\u0DD9\u0DDE", "\u0F72\u0F71\u0F73", "\u0F74\u0F71\u0F75", "\u0F80\u0FB2\u0F76\u0FB3\u0F78\u0F71\u0F81",
	"\u0FB5ཀ\u0F69\u0F90\u0FB9",
	"\u0FB7ག\u0F43ཌ\u0F4Dད\u0F52བ\u0F57ཛ\u0F5C\u0F92\u0F93\u0F9C\u0F9D\u0FA1\u0FA2\u0FA6\u0FA7\u0FAB\u0FAC", "\u102Eဥဦ",
	"\u1B35ᬅᬆᬇᬈᬉᬊᬋᬌᬍᬎᬑᬒ\u1B3A\u1B3B\u1B3C\u1B3D\u1B3E\u1B40\u1B3F\u1B41\u1B42\u1B43", "\U000110BA𑂙𑂚𑂛𑂜𑂥𑂫",
	"\U00011127\U00011131\U0001112E\U00011132\U0001112F", "\U0001133E\U00011347\U0001134B",
	"\U00011357\U00011347\U0001134C", "\U000113B8\U000113C2\U000113C7", "\U000113BB\U00011384\U00011385",
	"\U000113C2\U0001138B\U0001138E\U000113C2\U000113C5",
	"\U000113C9\U00011382\U00011383\U00011390\U00011391\U000113C2\U000113C8", "\U000114B0\U000114B9\U000114BC",
	"\U000114BA\U000114B9\U000114BB", "\U000114BD\U000114B9\U000114BE",
	"\U000115AF\U000115B8\U000115BA\U000115B9\U000115BB", "\U00011930\U00011935\U00011938",
	"\U0001611E\U0001611E\U00016121",
	"\U0001611F\U0001611E\U00016123\U00016129\U00016124\U00016121\U00016126\U00016122\U00016127",
	"\U00016120\U0001611E\U00016125\U00016121\U00016128", "\U00016129\U0001611E\U00016122",
	"\U00016D67\U00016D67\U00016D68\U00016D63\U00016D69\U00016D69\U00016D6A",
	"\U0001D165𝅗\U0001D15E𝅘\U0001D15F𝆹\U0001D1BB𝆺\U0001D1BC",
	"\U0001D16E\U0001D15F\U0001D160\U0001D1BB\U0001D1BD\U0001D1BC\U0001D1BE",
	"\U0001D16F\U0001D15F\U0001D161\U0001D1BB\U0001D1BF\U0001D1BC\U0001D1C0", "\U0001D170\U0001D15F\U0001D162",
	"\U0001D171\U0001D15F\U0001D163", "\U0001D172\U0001D15F\U0001D164",
}

// same are characters that equal another, each followed by it: the kelvin sign is a K.
const same = "\u0340\u0300\u0341\u0301\u0343\u0313\u0374ʹ\u037E;\u0387·\u1F71ά\u1F73έ\u1F75ή\u1F77ί\u1F79ό\u1F7Bύ\u1F7Dώ" +
	"\u1FBBΆ\u1FBEι\u1FC9Έ\u1FCBΉ\u1FD3ΐ\u1FDBΊ\u1FE3ΰ\u1FEBΎ\u1FEE΅\u1FEF`\u1FF9Ό\u1FFBΏ\u1FFD´\u2000\u2002" +
	"\u2001\u2003\u2126Ω\u212AK\u212BÅ\u2329〈\u232A〉"

// moving are the marks beside a letter, rather than on it, that Unicode lets change places with others after the same
// letter, as a musical note's stem and dot: accents too, then.
const moving = "\u1715\u1734\u1B44\u1BAA\u1BF2\u1BF3\u302E\u302F\uA953\uA9C0\U000111C0\U00011235\U0001134D\U000113CF" +
	"\U000116B6\U0001193D\U00011F41\U00016FF0\U00016FF1\U0001D165\U0001D166\U0001D16D\U0001D16E\U0001D16F\U0001D170" +
	"\U0001D171\U0001D172"

// han1 and han2 are Chinese characters Unicode has a second time: the first one's place, then for that and each after it
// the character it equals (itself for none).
const (
	han1 = "\uF900" +
		"豈更車賈滑串句龜龜契金喇奈懶癩羅蘿螺裸邏樂洛烙珞落酪駱亂卵欄爛蘭鸞嵐濫藍襤拉臘蠟廊朗浪狼郎來冷勞擄櫓爐盧老蘆虜路露魯鷺碌祿綠菉錄鹿論壟弄籠聾牢磊賂雷壘屢樓淚漏累縷陋勒肋凜凌稜綾菱陵讀拏樂諾丹寧怒率異北磻便復不泌數索參塞省葉說" +
		"殺辰沈拾若掠略亮兩凉梁糧良諒量勵呂女廬旅濾礪閭驪麗黎力曆歷轢年憐戀撚漣煉璉秊練聯輦蓮連鍊列劣咽烈裂說廉念捻殮簾獵令囹寧嶺怜玲瑩羚聆鈴零靈領例禮醴隸惡了僚寮尿料樂燎療蓼遼龍暈阮劉杻柳流溜琉留硫紐類六戮陸倫崙淪輪律慄栗率隆利吏履" +
		"易李梨泥理痢罹裏裡里離匿溺吝燐璘藺隣鱗麟林淋臨立笠粒狀炙識什茶刺切度拓糖宅洞暴輻行降見廓兀嗀﨎﨏塚﨑晴﨓﨔凞猪益礼神祥福靖精羽﨟蘒﨡諸﨣﨤逸都﨧﨨﨩飯飼館鶴郞隷侮僧免勉勤卑喝嘆器塀墨層屮悔慨憎懲敏既暑梅海渚漢煮爫琢碑社祉祈祐" +
		"祖祝禍禎穀突節練縉繁署者臭艹艹著褐視謁謹賓贈辶逸難響頻恵𤋮舘\uFA6E\uFA6F並况全侀充冀勇勺喝啕喙嗢塚墳奄奔婢嬨廒廙彩徭惘慎愈憎慠懲戴揄搜摒敖晴朗望杖歹殺流滛滋漢瀞煮瞧爵犯猪瑱甆画瘝瘟益盛直睊着磌窱節类絛練缾者荒華蝹" +
		"襁覆視調諸請謁諾諭謹變贈輸遲醙鉶陼難靖韛響頋頻鬒龜𢡊𢡄𣏕㮝䀘䀹𥉉𥳐𧻓齃龎"
	han2 = "\U0002F800" +
		"丽丸乁𠄢你侮侻倂偺備僧像㒞𠘺免兔兤具𠔜㒹內再𠕋冗冤仌冬况𩇟凵刃㓟刻剆割剷㔕勇勉勤勺包匆北卉卑博即卽卿卿卿𠨬灰及叟𠭣叫叱吆咞吸呈周咢哶唐啓啣善善喙喫喳嗂圖嘆圗噑噴切壮城埴堍型堲報墬𡓤売壷夆多夢奢𡚨𡛪姬娛娧姘婦㛮㛼嬈嬾嬾𡧈寃寘寧" +
		"寳𡬘寿将当尢㞁屠屮峀岍𡷤嵃𡷦嵮嵫嵼巡巢㠯巽帨帽幩㡢𢆃㡼庰庳庶廊𪎒廾𢌱𢌱舁弢弢㣇𣊸𦇚形彫㣣徚忍志忹悁㤺㤜悔𢛔惇慈慌慎慌慺憎憲憤憯懞懲懶成戛扝抱拔捐𢬌挽拼捨掃揤𢯱搢揅掩㨮摩摾撝摷㩬敏敬𣀊旣書晉㬙暑㬈㫤冒冕最暜肭䏙朗望朡杞杓𣏃㭉柺" +
		"枅桒梅𣑭梎栟椔㮝楂榣槪檨𣚣櫛㰘次𣢧歔㱎歲殟殺殻𣪍𡴋𣫺汎𣲼沿泍汧洖派海流浩浸涅𣴞洴港湮㴳滋滇𣻑淹潮𣽞𣾎濆瀹瀞瀛㶖灊災灷炭𠔥煅𤉣熜𤎫爨爵牐𤘈犀犕𤜵𤠔獺王㺬玥㺸㺸瑇瑜瑱璅瓊㼛甤𤰶甾𤲒異𢆟瘐𤾡𤾸𥁄㿼䀈直𥃳𥃲𥄙𥄳眞真真睊䀹瞋䁆䂖𥐝硎碌" +
		"磌䃣𥘦祖𥚚𥛅福秫䄯穀穊穏𥥼𥪧𥪧竮䈂𥮫篆築䈧𥲀糒䊠糨糣紀𥾆絣䌁緇縂繅䌴𦈨𦉇䍙𦋙罺𦌾羕翺者𦓚𦔣聠𦖨聰𣍟䏕育脃䐋脾媵𦞧𦞵𣎓𣎜舁舄辞䑫芑芋芝劳花芳芽苦𦬼若茝荣莭茣莽菧著荓菊菌菜𦰶𦵫𦳕䔫蓱蓳蔖𧏊蕤𦼬䕝䕡𦾱𧃒䕫虐虜虧虩蚩蚈蜎蛢蝹蜨蝫螆䗗" +
		"蟡蠁䗹衠衣𧙧裗裞䘵裺㒻𧢮𧥦䚾䛇誠諭變豕𧲨貫賁贛起𧼯𠠄跋趼跰𠣞軔輸𨗒𨗭邔郱鄑𨜮鄛鈸鋗鋘鉼鏹鐕𨯺開䦕閷𨵷䧦雃嶲霣𩅅𩈚䩮䩶韠𩐊䪲𩒖頋頋頩𩖶飢䬳餩馧駂駾䯎𩬰鬒鱀鳽䳎䳭鵧𪃎䳸𪄅𪈎𪊑麻䵖黹黾鼅鼏鼖鼻𪘀"
)

// twoInOne are the letters that sort as one or two others, a stroke or a form apart, each followed by those; with a ~,
// right after that letter. From Unicode's data too (compatibility decompositions), but for the strokes.
const twoInOne = "ß ss ẞ ss æ ae Æ ae œ oe Œ oe ø o Ø o đ d Đ d ð d Ð d ħ h Ħ h ł l Ł l ı i~ ŧ t~ Ŧ t~ ŋ n~ Ŋ n~ ə e~ Ə e~ Ǆ dz ǅ dz ǆ dz ª a " +
	"² 2 ³ 3 ¹ 1 º o ¼ 14 ½ 12 ¾ 34 Ĳ ij ĳ ij ſ s Ǉ lj ǈ lj ǉ lj Ǌ nj ǋ nj ǌ nj Ǳ dz ǲ dz ǳ dz ⁰ 0 ⁱ i ⁴ 4 ⁵ 5 ⁶ " +
	"6 ⁷ 7 ⁸ 8 ⁹ 9 ⁿ n ₀ 0 ₁ 1 ₂ 2 ₃ 3 ₄ 4 ₅ 5 ₆ 6 ₇ 7 ₈ 8 ₉ 9 ₐ a ₑ e ₒ o ₓ x ₕ h ₖ k ₗ l ₘ m ₙ n ₚ p ₛ s ₜ t ℂ " +
	"c ℊ g ℋ h ℌ h ℍ h ℎ h ℐ i ℑ i ℒ l ℓ l ℕ n № no ℙ p ℚ q ℛ r ℜ r ℝ r ℠ sm ℡ tel ™ tm ℤ z ℨ z ℬ b ℭ c ℯ e ℰ e ℱ " +
	"f ℳ m ℴ o ℹ i ℻ fax ⅅ d ⅆ d ⅇ e ⅈ i ⅉ j ⅐ 17 ⅑ 19 ⅒ 110 ⅓ 13 ⅔ 23 ⅕ 15 ⅖ 25 ⅗ 35 ⅘ 45 ⅙ 16 ⅚ 56 ⅛ 18 ⅜ 38 ⅝ " +
	"58 ⅞ 78 ⅟ 1 Ⅰ i Ⅱ ii Ⅲ iii Ⅳ iv Ⅴ v Ⅵ vi Ⅶ vii Ⅷ viii Ⅸ ix Ⅹ x Ⅺ xi Ⅻ xii Ⅼ l Ⅽ c Ⅾ d Ⅿ m ⅰ i ⅱ ii ⅲ iii ⅳ " +
	"iv ⅴ v ⅵ vi ⅶ vii ⅷ viii ⅸ ix ⅹ x ⅺ xi ⅻ xii ⅼ l ⅽ c ⅾ d ⅿ m ↉ 03 ﬀ ff ﬁ fi ﬂ fl ﬃ ffi ﬄ ffl ﬅ st ﬆ st"
