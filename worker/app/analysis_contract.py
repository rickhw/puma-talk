"""Model-independent analysis validation; safe to import on Linux."""
import re
import json
import hashlib
import math

PROMPT_VERSION='puma-v1'


def exact_quote(quote,segments):
    """Resolve one unambiguous source span, preserving all source characters."""
    joined='\n'.join(s['text'] for s in segments)
    positions=[i for i,c in enumerate(joined) if not c.isspace()]
    normalized=''.join(joined[i] for i in positions)
    needle=''.join(c for c in quote if not c.isspace())
    match=normalized.find(needle)
    if not needle or match<0 or normalized.find(needle,match+1)>=0:
        return None
    first,last=positions[match],positions[match+len(needle)-1]
    offset=0
    start=end=None
    for segment in segments:
        if offset<=first<offset+len(segment['text']):start=segment
        if offset<=last<offset+len(segment['text']):
            end=segment
            break
        offset+=len(segment['text'])+1
    return start,end['id'],joined[first:last+1]


def source_repeat_quote(quote,segment):
    """Restore one ASR stutter in a whole cited line; never edit source text."""
    needle=''.join(c for c in quote if not c.isspace())
    text=''.join(c for c in segment['text'] if not c.isspace())
    if len(needle)<5 or len(text)!=len(needle)+1:
        return False
    return any(text[i]==text[i-1] and '\u4e00'<=text[i]<='\u9fff'
               and text[:i]+text[i+1:]==needle for i in range(1,len(text)))


def blocks(segments, max_chars=6500):
    result, current, size = [], [], 0
    for segment in segments:
        if current and size + len(segment['text']) > max_chars:
            result.append(current)
            current, size = [], 0
        current.append(segment)
        size += len(segment['text'])
    if current:
        result.append(current)
    return result


def parse_json(text):
    text = re.sub(r'<think>.*?</think>', '', text, flags=re.S).strip()
    start, end = text.find('{'), text.rfind('}')
    if start < 0 or end < start:
        raise ValueError('模型沒有輸出 JSON')
    return json.loads(text[start:end + 1])


def validate_chunk(value, segments):
    by_id = {s['id']: s for s in segments}
    indices={s['id']:i for i,s in enumerate(segments)}
    if not isinstance(value.get('overview'), str) or not value['overview'].strip():
        raise ValueError('摘要缺失')
    def evidence(item):
        segment = by_id.get(item.get('segment_id'))
        quote = item.get('quote')
        if not isinstance(quote, str) or not quote.strip():
            raise ValueError('證據必須是指定逐字稿行的連續原文')
        end_id = segment['id'] if segment else None
        if not segment or quote not in segment['text']:
            # Prefer the cited line and its immediate ASR neighbours. A short
            # quote may repeat elsewhere without making this local span vague.
            index=indices.get(item.get('segment_id'))
            local=segments[max(0,index-1):index+2] if index is not None else []
            resolved=exact_quote(quote,local) or exact_quote(quote,segments)
            if resolved:
                segment,end_id,quote=resolved
            elif segment and source_repeat_quote(quote,segment):
                # The model omitted one repeated Chinese character. Store the
                # entire untouched ASR line, including that repeated character.
                quote=segment['text']
                end_id=segment['id']
            else:
                original=segment['text'][:160] if segment else '此 id 不在本段逐字稿中'
                raise ValueError('證據必須是指定逐字稿行的連續原文；'
                                 f'segment_id={item.get("segment_id")}，'
                                 f'quote={json.dumps(quote[:120],ensure_ascii=False)}，'
                                 f'該行原文={json.dumps(original,ensure_ascii=False)}')
        return {'start': segment['start'], 'segment_id': segment['id'], 'segment_end_id': end_id, 'quote': quote}
    highlights, terms = [], []
    for index,item in enumerate(value.get('highlights', [])):
        try:proof = evidence(item)
        except ValueError as error:raise ValueError(f'重點 {index+1} 引用錯誤：{error}') from error
        if not all(isinstance(item.get(k), str) and item[k].strip() for k in ('title', 'detail')):
            raise ValueError('重點欄位不完整')
        highlights.append({'title': item['title'], 'detail': item['detail'], **proof})
    for index,item in enumerate(value.get('terms', [])):
        try:proof = evidence(item)
        except ValueError as error:raise ValueError(f'術語 {index+1} 引用錯誤：{error}') from error
        for key in ('name_zh', 'name_en', 'abbreviation', 'definition', 'category'):
            if not isinstance(item.get(key), str):
                raise ValueError(f'術語缺少 {key}')
        if not item['name_zh'].strip() or not item['definition'].strip():
            raise ValueError('術語名稱與定義不得為空')
        if item['category'] not in ['人物與成長', '政治與公共事務', '社會與生活', '國際與安全', '文化與閱讀']:
            raise ValueError('無效術語分類')
        for key in ('aliases', 'related'):
            if not isinstance(item.get(key), list) or not all(isinstance(s, str) for s in item[key]):
                raise ValueError(f'{key} 必須是字串陣列')
        term = {k: item[k] for k in ('name_zh', 'name_en', 'abbreviation', 'definition', 'category', 'aliases', 'related')}
        canonical = item['name_en'].strip().casefold() or item['name_zh'].strip()
        term['key'] = hashlib.sha256(canonical.encode()).hexdigest()[:20]
        term['evidence'] = [proof]
        terms.append(term)
    if not highlights:
        raise ValueError('沒有重點')
    return {'overview': value['overview'], 'highlights': highlights, 'terms': terms}


def validate_submission(analysis, transcript, transcript_hash, source_hash):
    """Validate a remote result without importing or running a model on Linux."""
    if not isinstance(analysis,dict) or not isinstance(transcript,dict):
        raise ValueError('分析與逐字稿必須是 JSON object')
    segments = transcript.get('segments', [])
    if not isinstance(segments, list) or not 1 <= len(segments) <= 100000:
        raise ValueError('逐字稿片段數無效')
    positions, previous = {}, -1
    for index, segment in enumerate(segments):
        if not isinstance(segment,dict):
            raise ValueError('逐字稿片段必須是 object')
        identifier, start, end = segment.get('id'), segment.get('start'), segment.get('end')
        if (type(identifier) is not int or identifier in positions or not isinstance(segment.get('text'), str)
                or not segment['text'].strip() or len(segment['text']) > 50000
                or type(start) not in (float, int) or type(end) not in (float, int)
                or not math.isfinite(start) or not math.isfinite(end) or start < 0 or start < previous or end < start):
            raise ValueError('逐字稿格式或時間戳無效')
        positions[identifier] = index
        previous = start
    provenance = analysis.get('provenance', {})
    if not isinstance(provenance,dict):
        raise ValueError('來源資訊格式無效')
    if (transcript.get('source_sha256') != source_hash or provenance.get('transcript_sha256') != transcript_hash
            or provenance.get('coverage') != 'full-transcript' or provenance.get('segments') != len(segments)
            or provenance.get('chunks') != len(blocks(segments)) or provenance.get('engine') != 'mlx-lm'
            or transcript.get('engine') != 'mlx-whisper' or not isinstance(provenance.get('model'), str)
            or not isinstance(analysis.get('overview'), str)):
        raise ValueError('來源指紋、完整覆蓋範圍或本機引擎資訊不一致')
    def proof(evidence):
        if not isinstance(evidence,dict):
            raise ValueError('原文證據格式無效')
        first = positions.get(evidence.get('segment_id'))
        last = positions.get(evidence.get('segment_end_id', evidence.get('segment_id')))
        quote = evidence.get('quote')
        if (first is None or last is None or last < first or not isinstance(quote, str) or not quote.strip()
                or quote not in '\n'.join(s['text'] for s in segments[first:last + 1])
                or evidence.get('start') != segments[first]['start']):
            raise ValueError('遠端分析的引用文字或時間戳無法對上原文')
    if not isinstance(analysis.get('highlights'), list) or not analysis['highlights']:
        raise ValueError('缺少摘要重點')
    for highlight in analysis['highlights']:
        if not isinstance(highlight,dict):
            raise ValueError('摘要格式無效')
        if not all(isinstance(highlight.get(k), str) and highlight[k].strip() for k in ('title', 'detail')):
            raise ValueError('摘要格式無效')
        proof(highlight)
    if not isinstance(analysis.get('terms'), list) or len(analysis['terms']) > 1000:
        raise ValueError('術語格式無效')
    for term in analysis['terms']:
        if not isinstance(term,dict):
            raise ValueError('術語格式無效')
        if not all(isinstance(term.get(k), str) for k in ('name_zh','name_en','abbreviation','definition','category')):
            raise ValueError('術語欄位無效')
        if not term['name_zh'].strip() or not term['definition'].strip():
            raise ValueError('缺少術語名稱或定義')
        if term['category'] not in ('人物與成長','政治與公共事務','社會與生活','國際與安全','文化與閱讀'):
            raise ValueError('術語分類無效')
        for key in ('aliases', 'related'):
            if not isinstance(term.get(key), list) or not all(isinstance(v, str) for v in term[key]):
                raise ValueError('術語關聯格式無效')
        if not isinstance(term.get('evidence'), list) or not term['evidence']:
            raise ValueError('術語缺少原文證據')
        for evidence in term['evidence']:
            proof(evidence)
        canonical = term['name_en'].strip().casefold() or term['name_zh'].strip()
        term['key'] = hashlib.sha256(canonical.encode()).hexdigest()[:20]
    return analysis
